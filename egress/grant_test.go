package egress

import (
	"reflect"
	"slices"
	"testing"

	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// grantFixture is the media fixture plus a grantable floor namespace with a
// Service ("huddle", the old Huddle), a grantable one with a hidden Service
// (kube-system keeps its kube-dns from the fixture), a hidden floor
// namespace, and the core's two kinds that exist live.
func grantFixture() []k8sruntime.Object {
	hiddenFloor := ns("registry", map[string]string{HiddenLabel: HiddenValue})
	return append(fixture(),
		ns("huddle", nil),
		svc("huddle", "huddle-web", appSel("web"), sport("http", 80, intstr.FromInt32(8080))),
		slice("huddle", "huddle-web", "web-abc", "http", 8080, ptr(true), "10.244.0.40"),
		hiddenFloor,
		ns("cilium-secrets", nil),
		ns("proj-media", nil),
		svc("proj-media", "session", appSel("s"), sport("http", 80, intstr.FromInt32(80))),
	)
}

func floorNS(name string) Entry { return Entry{Namespace: name, Floor: true} }
func floorSvc(ns, name string, port int32) Entry {
	return Entry{Namespace: ns, Service: name, Port: port, Floor: true}
}

// TestFloorWhy: the floor refusal table, with the core a prefix and an exact
// name. Kills: dropping the core test (huddle-go-dev grantable), testing the
// core by exact name only (proj-media, huddle-go-anything grantable), dropping
// the not-floor test (media accepted as a grant), and a grant being accepted
// as an ordinary entry or an ordinary entry in the floor.
func TestFloorWhy(t *testing.T) {
	for e, want := range map[Entry]Reason{
		floorNS("kube-system"):                      "",
		floorNS("huddle"):                           "",
		floorNS("huddle-1812"):                      "",
		floorNS("huddle-test"):                      "",
		floorNS("registry"):                         "",
		floorNS("pai"):                              "",
		floorNS("huddle-go-dev"):                    ReasonCore,
		floorNS("huddle-go-prod-agents"):            ReasonCore,
		floorNS("huddle-go-anything-new"):           ReasonCore, // the prefix, even before it exists
		floorNS("proj-media"):                       ReasonCore,
		floorNS("proj-"):                            ReasonCore,
		floorNS("cilium-secrets"):                   ReasonCore,
		floorNS("common-secrets"):                   ReasonCore,
		floorNS("ingress-nginx"):                    ReasonCore,
		floorSvc("ingress-nginx", "controller", 80): ReasonCore,
		floorSvc("huddle-go-dev", "api", 0):         ReasonCore,
		floorSvc("proj-x", "api", 80):               ReasonCore,
		floorNS("media"):                            ReasonNotFloor,
		floorSvc("media", "tv", 0):                  ReasonNotFloor,
		nsEntry("kube-system"):                      ReasonFloor,
		nsEntry("huddle"):                           ReasonFloor,
		nsEntry("huddle-go-dev"):                    ReasonFloor,
		nsEntry("media"):                            "",
		clusterEntry():                              "",
	} {
		if got := FloorWhy(e); got != want {
			t.Errorf("FloorWhy(%#v) = %q, want %q", e, got, want)
		}
	}
}

// TestCoreAndGrantable pins the core to the owner's list (2026-11-30) and the
// grantable floor to the rest of the floor.
func TestCoreAndGrantable(t *testing.T) {
	if got := Core(); !reflect.DeepEqual(got, []string{"ingress-nginx", "cilium-secrets", "common-secrets"}) {
		t.Errorf("Core() = %v", got)
	}
	if got := CorePrefixes(); !reflect.DeepEqual(got, []string{"huddle-go", "proj-"}) {
		t.Errorf("CorePrefixes() = %v", got)
	}
	// Every core name is in the floor, so refusing the floor refuses the core.
	for _, n := range Core() {
		if !InFloor(n) || Grantable(n) {
			t.Errorf("core namespace %s: InFloor %v, Grantable %v", n, InFloor(n), Grantable(n))
		}
	}
	for _, p := range CorePrefixes() {
		if !InFloor(p+"x") || !InCore(p+"x") || Grantable(p+"x") {
			t.Errorf("core prefix %s: not refused as the core", p)
		}
	}
	// Every other floor name, and the old huddle namespaces, are grantable.
	for _, n := range slices.Concat(Floor(), []string{"huddle", "huddle-1812", "huddle-test"}) {
		if slices.Contains(Core(), n) {
			continue
		}
		if !Grantable(n) {
			t.Errorf("%s is not grantable", n)
		}
	}
	for _, n := range []string{"media", "kube-systems", "huddl", "my-huddle", "projx"} {
		if Grantable(n) || InCore(n) {
			t.Errorf("%s is grantable or core, but is outside the floor", n)
		}
	}
}

// TestCheckFloorGrants: the check of a grant over the cluster, and the
// refusals that need no cluster read. Kills: Check's early floor return
// ignoring Floor (a grant refused as the floor), lookupAs ignoring granted
// (kube-dns reported ReasonFloor on every port).
func TestCheckFloorGrants(t *testing.T) {
	d := started(t, grantFixture()...)
	for e, want := range map[Entry]Reason{
		floorNS("kube-system"):                  "",
		floorNS("huddle"):                       "",
		floorSvc("kube-system", "kube-dns", 0):  "",
		floorSvc("kube-system", "kube-dns", 53): "",
		floorSvc("kube-system", "kube-dns", 99): ReasonNotFound,
		floorSvc("kube-system", "nope", 0):      ReasonNotFound,
		floorNS("registry"):                     ReasonHidden, // hidden is honoured on the floor too
		floorNS("woodpecker"):                   ReasonNotFound,
		floorNS("huddle-go-dev"):                ReasonCore,
		floorNS("proj-media"):                   ReasonCore,
		floorNS("cilium-secrets"):               ReasonCore,
		floorNS("ingress-nginx"):                ReasonCore,
		floorSvc("proj-media", "session", 0):    ReasonCore,
		floorNS("media"):                        ReasonNotFloor,
		nsEntry("kube-system"):                  ReasonFloor,
	} {
		got, err := d.Check(e)
		if err != nil {
			t.Fatalf("Check(%#v): %v", e, err)
		}
		if got != want {
			t.Errorf("Check(%#v) = %q, want %q", e, got, want)
		}
	}
	// The refusals that need no read are made before the cache is.
	cold := New(nil, nil)
	for e, want := range map[Entry]Reason{floorNS("huddle-go-dev"): ReasonCore, floorNS("media"): ReasonNotFloor} {
		if got, err := cold.Check(e); err != nil || got != want {
			t.Errorf("Check(%#v) before sync = %q, %v; want %q", e, got, err, want)
		}
	}
}

// TestResolveFloorGrants: a grant builds an ordinary whole-namespace or
// Service rule, flagged Floor, and the core and the not-floor entries give
// none. Kills: the rule built without Floor, a grant of the core built, the
// selector or target port not read for a granted Service.
func TestResolveFloorGrants(t *testing.T) {
	d := started(t, grantFixture()...)
	got, err := d.Resolve([]Entry{floorNS("huddle"), floorSvc("kube-system", "kube-dns", 53),
		floorNS("huddle-go-dev"), floorNS("media"), floorNS("proj-media"), floorNS("registry")})
	if err != nil {
		t.Fatal(err)
	}
	dns := rule("kube-system", "kube-dns", map[string]string{"k8s-app": "kube-dns"}, 53, 53)
	dns.Floor = true
	want := []Rule{{Namespace: "huddle", Whole: true, Floor: true}, dns}
	if !reflect.DeepEqual(got.Rules, want) {
		t.Errorf("rules =\n%+v\nwant\n%+v", got.Rules, want)
	}
	wantSkipped := []Skipped{
		{floorNS("huddle-go-dev"), ReasonCore},
		{floorNS("media"), ReasonNotFloor},
		{floorNS("proj-media"), ReasonCore},
		{floorNS("registry"), ReasonHidden},
	}
	if !reflect.DeepEqual(got.Skipped, wantSkipped) {
		t.Errorf("skipped =\n%+v\nwant\n%+v", got.Skipped, wantSkipped)
	}
}

// TestResolveFloorGrantBesideTheCluster: the whole-cluster rule leaves the
// whole floor out, and a grant is its own extra rule beside it, not dropped as
// covered. Kills: dropCovered dropping a rule inside the cluster's Except
// list, the Except list losing a granted namespace.
func TestResolveFloorGrantBesideTheCluster(t *testing.T) {
	d := started(t, grantFixture()...)
	got, err := d.Resolve([]Entry{clusterEntry(), floorNS("huddle"), floorSvc("kube-system", "kube-dns", 0), svcEntry("media", "tv", 0)})
	if err != nil {
		t.Fatal(err)
	}
	var cluster *Rule
	var names []string
	for i, r := range got.Rules {
		if r.Cluster {
			cluster = &got.Rules[i]
			continue
		}
		names = append(names, r.Namespace+"/"+r.Service)
	}
	if cluster == nil {
		t.Fatalf("no cluster rule in %+v", got.Rules)
	}
	for _, n := range []string{"huddle", "kube-system", "huddle-go-dev", "registry", "proj-media", "cilium-secrets", "private"} {
		if !slices.Contains(cluster.Except, n) {
			t.Errorf("the cluster rule's Except list lacks %s: %v", n, cluster.Except)
		}
	}
	// The Service entry in media is inside the cluster rule's reach: dropped.
	if want := []string{"huddle/", "kube-system/kube-dns"}; !reflect.DeepEqual(names, want) {
		t.Errorf("rules beside the cluster rule = %v, want %v", names, want)
	}
}

// TestReachFloorGrants: session.md lists the Services a grant reaches (the
// reach is read from the floor, not from the list that leaves it out), and
// never those of the core. Kills: reach reading the outside-the-floor list for
// a granted namespace (empty), reading lookup without granted (empty).
func TestReachFloorGrants(t *testing.T) {
	d := started(t, grantFixture()...)
	res, err := d.Resolve([]Entry{floorNS("huddle"), floorSvc("kube-system", "kube-dns", 53)})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"huddle/huddle-web:80/TCP(http)", "kube-system/kube-dns:53/TCP(dns-tcp)"}
	if got := reachOf(res, len(res.Rules)); !reflect.DeepEqual(got, want) {
		t.Errorf("reach = %v\nwant %v", got, want)
	}
	// The whole-cluster rule's reach never includes the floor, granted or not.
	res, err = d.Resolve([]Entry{clusterEntry()})
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range reachOf(res, len(res.Rules)) {
		for _, bad := range []string{"huddle/", "kube-system/", "proj-media/"} {
			if len(line) >= len(bad) && line[:len(bad)] == bad {
				t.Errorf("the whole-cluster reach lists %s", line)
			}
		}
	}
}

// TestFloorNamespaces: the Admin's picker lists the grantable floor with its
// Services and the core marked and empty, and leaves out the hidden. Kills:
// listing the core's Services, not marking the core, listing a hidden floor
// namespace, listing a namespace outside the floor.
func TestFloorNamespaces(t *testing.T) {
	d := started(t, grantFixture()...)
	list, err := d.FloorNamespaces()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]FloorNamespace{}
	var order []string
	for _, n := range list {
		got[n.Name] = n
		order = append(order, n.Name)
	}
	if want := []string{"cilium-secrets", "huddle", "huddle-go-dev", "ingress-nginx", "kube-system", "proj-media"}; !reflect.DeepEqual(order, want) {
		t.Errorf("floor namespaces = %v, want %v", order, want)
	}
	for _, n := range []string{"cilium-secrets", "huddle-go-dev", "ingress-nginx", "proj-media"} {
		if !got[n].Core || len(got[n].Services) != 0 {
			t.Errorf("%s: core %v, %d Services; want core with none", n, got[n].Core, len(got[n].Services))
		}
	}
	for _, n := range []string{"huddle", "kube-system"} {
		if got[n].Core || len(got[n].Services) == 0 {
			t.Errorf("%s: core %v, %d Services; want grantable with Services", n, got[n].Core, len(got[n].Services))
		}
	}
	if _, ok := got["registry"]; ok {
		t.Error("a hidden floor namespace is listed")
	}
	cold := New(nil, nil)
	if _, err := cold.FloorNamespaces(); err == nil {
		t.Error("FloorNamespaces before sync did not fail")
	}
}

// TestEntryStringFloor: a grant says so in the audit and the notices.
func TestEntryStringFloor(t *testing.T) {
	for e, want := range map[Entry]string{
		floorNS("kube-system"):                  "floor namespace kube-system",
		floorSvc("kube-system", "kube-dns", 0):  "floor service kube-system/kube-dns",
		floorSvc("kube-system", "kube-dns", 53): "floor service kube-system/kube-dns:53",
	} {
		if got := e.String(); got != want {
			t.Errorf("%#v.String() = %q, want %q", e, got, want)
		}
	}
}
