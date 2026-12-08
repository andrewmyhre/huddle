package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/agentdocs"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/egress"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// IMM-2911: session.md lists the Services the launch's rules reach, read from
// the same discovery Resolution as the rules.

// launchResolver is SessionAPI.projectEgress over values a test sets.
type launchResolver struct {
	mu sync.Mutex
	l  EgressLaunch
}

func (r *launchResolver) resolve(context.Context, pgtype.UUID) (EgressLaunch, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.l, nil
}

func (r *launchResolver) set(l EgressLaunch) {
	r.mu.Lock()
	r.l = l
	r.mu.Unlock()
}

var lidarrFact = agentdocs.ServiceFact{Namespace: "media", Name: "lidarr", Ports: []agentdocs.PortFact{{Name: "http", Port: 8686, Protocol: "TCP"}}}

// LaunchEgress returns the Services of the rules it kept: the CIDR rules
// come first and shrink the room, so a Service whose rule fell over the cap
// is not listed. Kills: Services(len(res.Rules)) replaced by every rule (ns61
// to ns63 listed), the Reach not trimmed with the rules, the services not
// returned (empty list).
func TestLaunchEgressServicesFollowTheCap(t *testing.T) {
	t.Parallel()
	rows := []sqlc.ProjectEgress{}
	for _, c := range []string{"192.168.78.1/32", "192.168.78.2/32", "192.168.78.3/32"} {
		rows = append(rows, sqlc.ProjectEgress{Cidr: c, Ports: []int32{}})
	}
	a, targets, project := cidrLaunchRig(t, rows...)
	id, _ := newUUID()
	a.store.(*memEgressStore).rows = append(a.store.(*memEgressStore).rows,
		sqlc.ProjectEgress{ID: id, ProjectID: project, Kind: egressKindNamespace, Namespace: "media", CreatedBy: testSub})
	res := egress.Resolution{}
	for i := range egress.MaxRules {
		ns := fmt.Sprintf("ns%02d", i)
		res.Rules = append(res.Rules, egress.Rule{Namespace: ns, Whole: true})
		res.Reach = append(res.Reach, []egress.Service{{Namespace: ns, Name: "web", Ports: []egress.Port{{Name: "http", Port: 80, Protocol: "TCP"}}}})
	}
	targets.set(res, nil)
	l, err := a.LaunchEgress(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	room := egress.MaxRules - 3
	if len(l.Services) != room {
		t.Fatalf("%d Services, want the %d the kept rules reach", len(l.Services), room)
	}
	first, last := l.Services[0], l.Services[room-1]
	if first.Namespace != "ns00" || first.Name != "web" || last.Namespace != fmt.Sprintf("ns%02d", room-1) {
		t.Errorf("first %+v, last %+v", first, last)
	}
	if p := first.Ports; len(p) != 1 || p[0] != (agentdocs.PortFact{Name: "http", Port: 80, Protocol: "TCP"}) {
		t.Errorf("ports = %+v", p)
	}
}

// The wrapper keeps LaunchServiceEgress's own answer.
func TestLaunchServiceEgressIsLaunchEgressRules(t *testing.T) {
	t.Parallel()
	a, _, targets, project := launchRig(t, egress.Entry{Namespace: "media"})
	targets.set(egress.Resolution{Rules: []egress.Rule{tvRule()}, Reach: [][]egress.Service{{{Namespace: "media", Name: "tv"}}}}, nil)
	rules, _, err := a.LaunchServiceEgress(context.Background(), project)
	if err != nil || len(rules) != 1 {
		t.Fatalf("rules = %+v, err %v", rules, err)
	}
}

// No discovery, no Services: an outage lists none, since the pod has none of
// the project's Service rules either.
func TestLaunchEgressOutageListsNoServices(t *testing.T) {
	t.Parallel()
	a, _, targets, project := launchRig(t, egress.Entry{Namespace: "media"})
	targets.set(egress.Resolution{}, egress.ErrNotSynced)
	l, err := a.LaunchEgress(context.Background(), project)
	if err != nil || len(l.Services) != 0 || len(l.Notices) != 1 {
		t.Fatalf("launch = %+v, err %v", l, err)
	}
}

// A launch's session.md carries the Services the resolver returned, with the
// full DNS name and the port. Kills: sessionFacts not copying the plan's
// Services, withProjectEgress dropping them.
func TestLaunchSessionContextListsServices(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	res := &launchResolver{l: EgressLaunch{Rules: []runtime.ServiceEndpoint{{Namespace: "media", Whole: true}}, Services: []agentdocs.ServiceFact{lidarrFact}}}
	rig.api.WithEgressLaunch(res.resolve)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	got := sessionEnv(t, rig, 0)
	for _, want := range []string{"lidarr.media.svc.cluster.local: 8686/TCP (http)", "full DNS name"} {
		if !strings.Contains(got, want) {
			t.Errorf("session.md lacks %q:\n%s", want, got)
		}
	}
}

// A live egress push re-renders the Services from the same plan as the rules.
// Kills: setSessionNetwork keeping the old Services, the push passing nil.
func TestEgressPushRefreshesServices(t *testing.T) {
	t.Parallel()
	rig := newEgressPushRig(t, nil, false)
	res := &launchResolver{}
	rig.api.WithEgressLaunch(res.resolve)
	res.set(EgressLaunch{Rules: []runtime.ServiceEndpoint{{Namespace: "media", Whole: true}}, Services: []agentdocs.ServiceFact{lidarrFact}})
	rig.changed(t)
	rig.s.mu.Lock()
	docs := append([]string(nil), rig.s.ctxDocs...)
	rig.s.mu.Unlock()
	if len(docs) == 0 || !strings.Contains(docs[len(docs)-1], "lidarr.media.svc.cluster.local: 8686/TCP (http)") {
		t.Fatalf("documents = %v", docs)
	}
	// The rule goes: so does the Service.
	res.set(EgressLaunch{})
	rig.changed(t)
	rig.s.mu.Lock()
	docs = append([]string(nil), rig.s.ctxDocs...)
	rig.s.mu.Unlock()
	if last := docs[len(docs)-1]; strings.Contains(last, "lidarr") {
		t.Errorf("a removed rule's Service is still listed:\n%s", last)
	}
}

// IMM-3114: a project holding the whole-network row launches with exactly
// that one rule even while discovery is off or still reading the cluster, and
// even when its CIDR rows alone would fill the cap.
func TestLaunchEgressWholeNetworkNeedsNoDiscovery(t *testing.T) {
	t.Parallel()
	rows := []sqlc.ProjectEgress{}
	for i := range egress.MaxRules {
		rows = append(rows, sqlc.ProjectEgress{Cidr: fmt.Sprintf("192.168.%d.%d/32", 78+i/250, 1+i%250), Ports: []int32{}})
	}
	a, targets, project := cidrLaunchRig(t, rows...)
	id, _ := newUUID()
	a.store.(*memEgressStore).rows = append(a.store.(*memEgressStore).rows,
		sqlc.ProjectEgress{ID: id, ProjectID: project, Kind: egressKindCluster, CreatedBy: testSub})
	targets.set(egress.Resolution{}, egress.ErrNotSynced)
	l, err := a.LaunchEgress(context.Background(), project)
	if err != nil || len(l.Rules) != 1 || !l.Rules[0].Cluster || len(l.Notices) != 0 {
		t.Fatalf("launch = %+v, err %v; want the one whole-network rule and no notice", l, err)
	}
}
