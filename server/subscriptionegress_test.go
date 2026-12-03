package server

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// The egress of a launch on a subscription (IMM-2958): SubscriptionHosts
// resolved through LaunchEgress, as a provider's address is.

func addrs(s ...string) []netip.Addr {
	out := make([]netip.Addr, len(s))
	for i, a := range s {
		out[i] = netip.MustParseAddr(a)
	}
	return out
}

func ep(cidr string) runtime.Endpoint { return runtime.Endpoint{CIDR: cidr, Port: 443} }

// TestHostEndpoints: both hosts are resolved and their answers merged, sorted
// and de-duplicated, as /32 and /128 blocks on the port; and an answer that
// should not be allowed refuses the whole launch.
func TestHostEndpoints(t *testing.T) {
	t.Parallel()
	hosts := []string{"a.example", "b.example"}
	tooMany := make([]netip.Addr, LaunchEgressMax+1)
	for i := range tooMany {
		tooMany[i] = netip.AddrFrom4([4]byte{8, 8, 8, byte(i + 1)})
	}
	exactly := tooMany[:LaunchEgressMax]
	for _, tc := range []struct {
		name    string
		answers map[string][]netip.Addr
		want    []runtime.Endpoint
		wantErr string
	}{
		{"two hosts, a shared answer kept once", map[string][]netip.Addr{
			"a.example": addrs("8.8.4.4", "2607:6bc0::10"), "b.example": addrs("2607:6bc0::10", "8.8.8.8", "8.8.4.4"),
		}, []runtime.Endpoint{ep("8.8.4.4/32"), ep("2607:6bc0::10/128"), ep("8.8.8.8/32")}, ""},
		{"a mapped v4 answer is held to the v4 rules", map[string][]netip.Addr{
			"a.example": addrs("::ffff:8.8.8.8"), "b.example": addrs("8.8.8.8"),
		}, []runtime.Endpoint{ep("8.8.8.8/32")}, ""},
		{"exactly the cap is fine", map[string][]netip.Addr{"a.example": exactly, "b.example": addrs("1.1.1.1")}, nil, ""},
		{"over the cap refuses", map[string][]netip.Addr{"a.example": addrs("8.8.8.8"), "b.example": tooMany}, nil, "limit is"},
		{"a private answer refuses", map[string][]netip.Addr{"a.example": addrs("8.8.8.8"), "b.example": addrs("10.0.0.5")}, nil, "not allowed"},
		{"a loopback answer refuses", map[string][]netip.Addr{"a.example": addrs("127.0.0.1"), "b.example": addrs("8.8.8.8")}, nil, "not allowed"},
		{"a non-global v6 answer refuses", map[string][]netip.Addr{"a.example": addrs("8.8.8.8"), "b.example": addrs("fd00::1")}, nil, "not allowed"},
		{"a host with no answer refuses", map[string][]netip.Addr{"a.example": addrs("8.8.8.8"), "b.example": {}}, nil, "no address"},
		{"an unresolvable host refuses", map[string][]netip.Addr{"a.example": addrs("8.8.8.8")}, nil, "did not resolve"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := &subResolver{answers: tc.answers}
			e := &LaunchEgress{Resolver: res, Log: zap.NewNop()}
			got, err := e.HostEndpoints(context.Background(), hosts, 443)
			if tc.wantErr != "" {
				if !errors.Is(err, ErrLaunchEgress) || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want ErrLaunchEgress containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.want != nil && !reflect.DeepEqual(got, tc.want) {
				t.Errorf("endpoints = %v, want %v", got, tc.want)
			}
			if len(got) == 0 {
				t.Error("no endpoints")
			}
			if !slices.Equal(res.asked, hosts) {
				t.Errorf("hosts resolved = %v, want %v in order", res.asked, hosts)
			}
		})
	}
}

// TestLaunchEgressForHosts: nothing when per-launch egress is off (as for a
// provider), the hosts' addresses on 443 when on.
func TestLaunchEgressForHosts(t *testing.T) {
	t.Parallel()
	if got, err := (*ProviderAPI)(nil).LaunchEgressForHosts(context.Background(), SubscriptionHosts); got != nil || err != nil {
		t.Errorf("nil provider API = %v %v, want none", got, err)
	}
	if got, err := (&ProviderAPI{}).LaunchEgressForHosts(context.Background(), SubscriptionHosts); got != nil || err != nil {
		t.Errorf("egress off = %v %v, want none", got, err)
	}
	res := &subResolver{answers: map[string][]netip.Addr{
		"api.anthropic.com": addrs("160.79.104.10"), "platform.claude.com": addrs("160.79.104.11"),
	}}
	p := (&ProviderAPI{}).WithLaunchEgress(&LaunchEgress{Resolver: res})
	got, err := p.LaunchEgressForHosts(context.Background(), SubscriptionHosts)
	if err != nil {
		t.Fatal(err)
	}
	if want := []runtime.Endpoint{ep("160.79.104.10/32"), ep("160.79.104.11/32")}; !reflect.DeepEqual(got, want) {
		t.Errorf("endpoints = %v, want %v", got, want)
	}
}

// TestSubscriptionPlanEgressIsTheHostsOnly: the planned ProviderEgress of a
// subscription launch is exactly the SubscriptionHosts' addresses and nothing
// from a provider (its base URL is never resolved), while a provider launch
// through the same planner still resolves its own address and not the hosts'.
func TestSubscriptionPlanEgressIsTheHostsOnly(t *testing.T) {
	t.Parallel()
	res := &subResolver{answers: map[string][]netip.Addr{
		"api.anthropic.com": addrs("160.79.104.10"), "platform.claude.com": addrs("160.79.104.11"),
		"llm.example.com": addrs("8.8.8.8"),
	}}
	planner := &HarnessPlanner{providers: (&ProviderAPI{}).WithLaunchEgress(&LaunchEgress{Resolver: res})}
	provider := sqlc.Provider{Name: "Local", Kind: string(KindOpenAICompatible), BaseUrl: "https://llm.example.com"}

	sub, err := planner.forLaunch(context.Background(), labPlan{subscription: subMine, provider: provider})
	if err != nil {
		t.Fatal(err)
	}
	if want := []runtime.Endpoint{ep("160.79.104.10/32"), ep("160.79.104.11/32")}; !reflect.DeepEqual(sub.egress, want) {
		t.Errorf("subscription egress = %v, want exactly %v", sub.egress, want)
	}
	if slices.Contains(res.asked, "llm.example.com") {
		t.Errorf("a subscription launch resolved the provider's host: %v", res.asked)
	}

	res.asked = nil
	plain, err := planner.withEgress(context.Background(), labPlan{provider: provider})
	if err != nil {
		t.Fatal(err)
	}
	if want := []runtime.Endpoint{ep("8.8.8.8/32")}; !reflect.DeepEqual(plain.egress, want) {
		t.Errorf("provider egress = %v, want %v", plain.egress, want)
	}
	if !slices.Equal(res.asked, []string{"llm.example.com"}) {
		t.Errorf("a provider launch resolved %v, want only its own host", res.asked)
	}

	// A subscription whose host cannot be allowed is refused, 422, with no egress.
	res.answers["platform.claude.com"] = addrs("10.1.2.3")
	if _, err := planner.forLaunch(context.Background(), labPlan{subscription: subMine, provider: provider}); err == nil {
		t.Error("a launch with a private host answer was accepted")
	}
}
