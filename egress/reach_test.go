package egress

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/intstr"
)

// reachOf is the Services a resolution reaches, as "ns/name:port/proto(name)"
// strings, for a short comparison.
func reachOf(res Resolution, n int) []string {
	var out []string
	for _, s := range res.Services(n) {
		var ports []string
		for _, p := range s.Ports {
			ports = append(ports, fmt.Sprintf("%d/%s(%s)", p.Port, p.Protocol, p.Name))
		}
		out = append(out, s.Namespace+"/"+s.Name+":"+strings.Join(ports, ","))
	}
	return out
}

// TestReachWholeNamespace (IMM-2911): a namespace row reaches every visible
// Service with a selectable port: not the hidden one, not the host-network
// one, not the ExternalName one. Kills: listing Services without the
// selectable filter (jellyfin, upstream appear), skipping the hidden filter
// (admin appears), picking the wrong namespace (assertion on the list).
func TestReachWholeNamespace(t *testing.T) {
	d := started(t, fixture()...)
	res, err := d.Resolve([]Entry{nsEntry("media")})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"media/bazarr:6767/TCP(http)",
		"media/lidarr:8686/TCP(http)",
		"media/movies:7878/TCP(http)",
		"media/seerr:5055/TCP(http)",
		"media/tv:8989/TCP(http)",
	}
	if got := reachOf(res, len(res.Rules)); !reflect.DeepEqual(got, want) {
		t.Errorf("reach = %v\nwant %v", got, want)
	}
}

// TestReachServiceRows: a Service row reaches that Service, only its
// selected port, and only when it is selectable (prom's grpc port is not).
// Kills: ignoring ServicePort (all ports listed), dropping the selectable
// filter on a Service row.
func TestReachServiceRows(t *testing.T) {
	d := started(t, fixture()...)
	res, err := d.Resolve([]Entry{svcEntry("monitoring", "prom", 0), svcEntry("media", "tv", 8989)})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"media/tv:8989/TCP(http)", "monitoring/prom:9090/TCP(web)"}
	if got := reachOf(res, len(res.Rules)); !reflect.DeepEqual(got, want) {
		t.Errorf("reach = %v\nwant %v", got, want)
	}
}

// TestReachWholeCluster: a cluster row (the whole network, IMM-3114) reaches
// everything, but session.md lists only discovery's own list: every Service
// outside the floor and the hidden namespaces. Kills: listing the floor or a
// hidden namespace (private, kube-system, huddle-go-dev appear), listing a
// Service without a selectable port (monitoring/grafana, upstream appear).
func TestReachWholeCluster(t *testing.T) {
	d := started(t, fixture()...)
	res, err := d.Resolve([]Entry{clusterEntry(), svcEntry("media", "tv", 0)})
	if err != nil {
		t.Fatal(err)
	}
	got := reachOf(res, len(res.Rules))
	for _, bad := range []string{"private/", "kube-system/", "ingress-nginx/", "huddle-go-dev/", "media/admin", "media/jellyfin", "media/upstream", "monitoring/grafana", "monitoring/dns"} {
		for _, g := range got {
			if strings.HasPrefix(g, bad) {
				t.Errorf("reach lists %q, which discovery does not list", g)
			}
		}
	}
	for _, want := range []string{"media/tv:8989/TCP(http)", "media/lidarr:8686/TCP(http)", "monitoring/prom:9090/TCP(web)"} {
		found := false
		for _, g := range got {
			found = found || strings.HasPrefix(g, want)
		}
		if !found {
			t.Errorf("reach lacks %q: %v", want, got)
		}
	}
	// The tv Service row is inside the cluster rule: listed once, not twice.
	n := 0
	for _, g := range got {
		if strings.HasPrefix(g, "media/tv:") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("media/tv listed %d times in %v", n, got)
	}
}

// TestReachFollowsTheCap: a rule past the cap reaches nothing, so
// Services(n) with n the kept rules leaves its Services out. Kills: Services
// ignoring n.
func TestReachFollowsTheCap(t *testing.T) {
	d := started(t, fixture()...)
	res, err := d.Resolve([]Entry{svcEntry("media", "tv", 0), svcEntry("media", "lidarr", 0)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rules) != 2 {
		t.Fatalf("rules = %+v", res.Rules)
	}
	if got, want := reachOf(res, 1), []string{"media/lidarr:8686/TCP(http)"}; !reflect.DeepEqual(got, want) {
		t.Errorf("first rule reach = %v, want %v", got, want)
	}
	if got := reachOf(res, 0); len(got) != 0 {
		t.Errorf("no rules kept but reach = %v", got)
	}
	if got := reachOf(res, 99); len(got) != 2 {
		t.Errorf("n past the end = %v, want both", got)
	}
}

// TestReachMergesPorts: two rows of one Service's ports give one Service
// with both ports, sorted; a repeated port is not doubled. Kills: not merging
// (two entries), not sorting.
func TestReachMergesPorts(t *testing.T) {
	r := Resolution{Reach: [][]Service{
		{{Namespace: "n", Name: "s", Ports: []Port{{Name: "b", Port: 9, Protocol: "TCP"}}}},
		{{Namespace: "n", Name: "s", Ports: []Port{{Name: "a", Port: 2, Protocol: "TCP"}, {Name: "b", Port: 9, Protocol: "TCP"}}}},
	}}
	got := r.Services(2)
	if len(got) != 1 || len(got[0].Ports) != 2 || got[0].Ports[0].Port != 2 || got[0].Ports[1].Port != 9 {
		t.Errorf("services = %+v", got)
	}
}

// TestReachRuleDirect: reach is a function of the rule, over the same
// snapshot: a cluster rule lists every namespace discovery lists, and a
// Service rule lists only the port it came from when the Service has several
// selectable ones. Kills: a cluster rule leaving a namespace out, ignoring
// ServicePort (both ports listed).
func TestReachRuleDirect(t *testing.T) {
	yes := ptr(true)
	two := svc("media", "two", appSel("two"), sport("a", 80, intstr.FromInt32(8080)), sport("b", 81, intstr.FromInt32(8081)))
	s := snapshotOf(node("node-a", nodeIP), ns("media", nil), ns("tools", nil), two,
		slice("media", "two", "two-a", "a", 8080, yes, "10.244.0.40"),
		slice("media", "two", "two-b", "b", 8081, yes, "10.244.0.41"),
		svc("tools", "wiki", appSel("wiki"), sport("http", 80, intstr.FromInt32(80))),
		slice("tools", "wiki", "wiki-a", "http", 80, yes, "10.244.0.42"))
	var cache []Namespace
	got := s.reach(Rule{Cluster: true}, &cache)
	if len(got) != 2 || got[0].Name != "two" || got[1].Name != "wiki" {
		t.Errorf("cluster reach = %+v, want media/two and tools/wiki", got)
	}
	got = s.reach(Rule{Namespace: "media", Service: "two", ServicePort: 81, Port: 8081}, &cache)
	if len(got) != 1 || len(got[0].Ports) != 1 || got[0].Ports[0].Port != 81 {
		t.Errorf("service rule for port 81 reach = %+v", got)
	}
}
