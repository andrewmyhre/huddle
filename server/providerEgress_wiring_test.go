package server

import (
	"context"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// The wiring (IMM-2260): a plan's resolved addresses reach runtime.Spec for a
// session launch, a refusal is a 422 with no launch, and a
// path that does not launch makes no lookup.

func egressFor(res HostResolver) *HarnessPlanner {
	return &HarnessPlanner{providers: (&ProviderAPI{}).WithLaunchEgress(&LaunchEgress{Resolver: res})}
}

var wantEgress = []runtime.Endpoint{{CIDR: "203.0.113.7/32", Port: 443}}

// withEgress is what turns a plan into a launch plan: endpoints on success, a
// 422 naming the host on a refusal, nothing when the setting is off.
func TestPlannerWithEgress(t *testing.T) {
	t.Parallel()
	row := sqlc.Provider{Kind: "openai_compatible", BaseUrl: "https://a.example"}
	l := egressFor(&stubResolver{all: []string{"203.0.113.7"}})
	p, err := l.withEgress(context.Background(), labPlan{provider: row})
	if err != nil || !reflect.DeepEqual(p.egress, wantEgress) {
		t.Fatalf("got %v, %v", p.egress, err)
	}
	_, err = egressFor(&stubResolver{all: []string{"10.0.0.5"}}).withEgress(context.Background(), labPlan{provider: row})
	if status := statusOf(err); status != http.StatusUnprocessableEntity {
		t.Errorf("private answer: err = %v (status %d), want a 422", err, status)
	}
	off := &HarnessPlanner{providers: &ProviderAPI{}}
	if p, err := off.withEgress(context.Background(), labPlan{provider: row}); err != nil || p.egress != nil {
		t.Errorf("off: %v, %v", p.egress, err)
	}
}

// A session's create carries the endpoints into the launch's spec, and a
// refused resolution is a 422 with no launch.
func TestSessionLaunchCarriesEgress(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	res := &stubResolver{all: []string{"203.0.113.7"}}
	rig.api.withEgress = egressFor(res).withEgress
	rig.create(t, "hello")
	deadline := time.Now().Add(loadFactor * 5 * time.Second)
	for len(rig.launcher.all()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	got := rig.launcher.all()
	if len(got) != 1 || !reflect.DeepEqual(got[0].spec.ProviderEgress, wantEgress) {
		t.Fatalf("launches = %d, spec egress = %v, want %v", len(got), func() any {
			if len(got) > 0 {
				return got[0].spec.ProviderEgress
			}
			return nil
		}(), wantEgress)
	}
	if !reflect.DeepEqual(res.calls, []string{"api.anthropic.com"}) {
		t.Errorf("lookups = %v, want one for the provider's host", res.calls)
	}
}

func TestSessionRefusedEgressIs422WithNoLaunch(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.withEgress = egressFor(&stubResolver{all: []string{"10.0.0.5"}}).withEgress
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "hello"))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(rig.launcher.all()); n != 0 {
		t.Errorf("launches = %d, want none", n)
	}
}

// providerInline reads the provider for a message with attachments and does
// not launch, so it makes no lookup.
func TestProviderInlineMakesNoLookup(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	res := &stubResolver{all: []string{"203.0.113.7"}}
	rig.api.withEgress = egressFor(res).withEgress
	pid, err := parseUUID(rig.project)
	if err != nil {
		t.Fatal(err)
	}
	prov, err := parseUUID(rig.provider)
	if err != nil {
		t.Fatal(err)
	}
	row := sqlc.Session{ProjectID: pid, ProviderID: prov, HarnessKind: LabHarnessClaude, Model: "claude-test"}
	if _, err := rig.api.providerInline(context.Background(), row, true); err != nil {
		t.Fatal(err)
	}
	if len(res.calls) != 0 {
		t.Errorf("lookups = %v, want none on a path that does not launch", res.calls)
	}
}

// A resume relaunches the harness, so it resolves again against the provider
// as it is now: after the provider's address changed, the relaunch's spec
// carries the new provider's endpoints, from a fresh lookup (IMM-2260).
func TestSessionResumeResolvesTheNewProvider(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	res := &stubResolver{answers: map[string][]string{
		"api.anthropic.com": {"203.0.113.7"},
		"moved.example":     {"198.51.100.9"},
	}}
	rig.api.withEgress = egressFor(res).withEgress
	var moved atomic.Bool
	orig := rig.api.plan
	rig.api.plan = func(ctx context.Context, org pgtype.UUID, c LabConfig) (labPlan, error) {
		p, err := orig(ctx, org, c)
		if err == nil && moved.Load() {
			p.provider.BaseUrl = "https://moved.example"
		}
		return p, err
	}

	c := rig.create(t, "first")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	if got := rig.launcher.all(); len(got) != 1 || !reflect.DeepEqual(got[0].spec.ProviderEgress, wantEgress) {
		t.Fatalf("first launch egress = %v, want %v", got, wantEgress)
	}
	lookups := len(res.calls)

	moved.Store(true)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	waitUntil(t, "relaunch", func() bool { return len(rig.launcher.all()) == 2 })
	want := []runtime.Endpoint{{CIDR: "198.51.100.9/32", Port: 443}}
	if got := rig.launcher.all()[1].spec.ProviderEgress; !reflect.DeepEqual(got, want) {
		t.Errorf("relaunch egress = %v, want %v (the new provider's)", got, want)
	}
	if !reflect.DeepEqual(res.calls[lookups:], []string{"moved.example"}) {
		t.Errorf("lookups at resume = %v, want a fresh one for moved.example", res.calls[lookups:])
	}
}
