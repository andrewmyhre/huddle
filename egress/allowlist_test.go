package egress

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
)

func rule(namespace, service string, sel map[string]string, servicePort, target int32) Rule {
	return Rule{Namespace: namespace, Selector: sel, Port: target, Service: service, ServicePort: servicePort}
}

func nsEntry(name string) Entry { return Entry{Namespace: name} }

// clusterEntry is the whole-cluster entry.
func clusterEntry() Entry { return Entry{Cluster: true} }

func wholeRule(namespace string) Rule { return Rule{Namespace: namespace, Whole: true} }

func svcEntry(namespace, name string, port int32) Entry {
	return Entry{Namespace: namespace, Service: name, Port: port}
}

// TestCheckEntries: every reason an entry is refused at write time, over the
// media fixture, and the entries that pass.
func TestCheckEntries(t *testing.T) {
	d := started(t, fixture()...)
	for e, want := range map[Entry]Reason{
		nsEntry("media"):       "",
		nsEntry("monitoring"):  "", // hidden label "yes" is not "true"
		nsEntry("empty"):       "", // allowed: one rule for the namespace, whatever it holds
		clusterEntry():         "",
		nsEntry("private"):     ReasonHidden,
		nsEntry("kube-system"): ReasonFloor,
		// A label cannot lift the floor, and a prefix is the floor too.
		nsEntry("ingress-nginx"): ReasonFloor,
		nsEntry("huddle-go-dev"): ReasonFloor,
		nsEntry("huddle-new"):    ReasonFloor, // in the floor even before it exists
		nsEntry("gone"):          ReasonNotFound,

		svcEntry("media", "tv", 0):                    "",
		svcEntry("media", "tv", 8989):                 "",
		svcEntry("media", "seerr", 5055):              "",
		svcEntry("media", "tv", 1234):                 ReasonNotFound,
		svcEntry("media", "nope", 0):                  ReasonNotFound,
		svcEntry("gone", "tv", 0):                     ReasonNotFound,
		svcEntry("media", "jellyfin", 0):              ReasonHostNetwork,
		svcEntry("media", "jellyfin", 8096):           ReasonHostNetwork,
		svcEntry("media", "admin", 0):                 ReasonHidden,
		svcEntry("media", "admin", 9000):              ReasonHidden,
		svcEntry("media", "bazarr", 0):                "", // hidden "false" is visible
		svcEntry("private", "vault", 0):               ReasonHidden,
		svcEntry("media", "upstream", 0):              ReasonNoSelector,
		svcEntry("monitoring", "dns", 53):             ReasonNotTCP,
		svcEntry("monitoring", "grafana", 0):          ReasonTargetPortUnresolved,
		svcEntry("monitoring", "prom", 0):             "", // web resolves, grpc does not
		svcEntry("monitoring", "prom", 10901):         ReasonTargetPortUnresolved,
		svcEntry("kube-system", "kube-dns", 53):       ReasonFloor,
		svcEntry("huddle-go-dev", "huddle-go-api", 0): ReasonFloor,
	} {
		got, err := d.Check(e)
		if err != nil {
			t.Fatalf("Check(%s): %v", e, err)
		}
		if got != want {
			t.Errorf("Check(%s) = %q, want %q", e, got, want)
		}
	}
}

// TestCheckBeforeSync: the floor is refused without the cache; anything
// else waits for it.
func TestCheckBeforeSync(t *testing.T) {
	d := New(fake.NewClientset(fixture()...), nil) // never started
	if got, err := d.Check(nsEntry("kube-system")); err != nil || got != ReasonFloor {
		t.Errorf("Check(kube-system) before sync = %q, %v; want floor, nil", got, err)
	}
	if _, err := d.Check(nsEntry("media")); !errors.Is(err, ErrNotSynced) {
		t.Errorf("Check(media) before sync: err = %v, want ErrNotSynced", err)
	}
	if _, err := d.Resolve([]Entry{nsEntry("media")}); !errors.Is(err, ErrNotSynced) {
		t.Errorf("Resolve before sync: err = %v, want ErrNotSynced", err)
	}
}

// TestResolveTheMediaProject: the media project's allow-list as the owner
// would set it, plus one entry per way an entry is skipped.
func TestResolveTheMediaProject(t *testing.T) {
	d := started(t, fixture()...)
	entries := []Entry{
		svcEntry("media", "tv", 0), // inside the media namespace entry: dropped
		nsEntry("media"),
		svcEntry("monitoring", "prom", 0),
		svcEntry("media", "jellyfin", 0),
		nsEntry("private"),
		nsEntry("empty"),
		nsEntry("gone"),
		svcEntry("media", "admin", 9000),
		nsEntry("kube-system"),
		svcEntry("media", "tv", 1234),
	}
	got, err := d.Resolve(entries)
	if err != nil {
		t.Fatal(err)
	}
	// One rule for the whole media namespace and one for the empty one, each
	// whatever it holds (IMM-2761), then prom's Service port.
	want := []Rule{
		wholeRule("empty"),
		wholeRule("media"),
		rule("monitoring", "prom", appSel("prom"), 9090, 9090),
	}
	if !reflect.DeepEqual(got.Rules, want) {
		t.Errorf("rules =\n%+v\nwant\n%+v", got.Rules, want)
	}
	wantSkipped := []Skipped{
		{svcEntry("media", "jellyfin", 0), ReasonHostNetwork},
		{nsEntry("private"), ReasonHidden},
		{nsEntry("gone"), ReasonNotFound},
		{svcEntry("media", "admin", 9000), ReasonHidden},
		{nsEntry("kube-system"), ReasonFloor},
		{svcEntry("media", "tv", 1234), ReasonNotFound},
	}
	if !reflect.DeepEqual(got.Skipped, wantSkipped) {
		t.Errorf("skipped =\n%+v\nwant\n%+v", got.Skipped, wantSkipped)
	}
	if len(got.OverCap) != 0 {
		t.Errorf("over cap = %+v, want none", got.OverCap)
	}
	// The rules are copies: changing one leaves the cache alone.
	got.Rules[2].Selector["x"] = "y"
	again, _ := d.Resolve([]Entry{svcEntry("monitoring", "prom", 0)})
	if _, ok := again.Rules[0].Selector["x"]; ok {
		t.Error("a rule's selector is the cache's own map")
	}
}

// TestResolveMergesOneSelector: two Services fronting the same pods on the
// same port give one rule; on another port, two.
func TestResolveMergesOneSelector(t *testing.T) {
	objs := []k8sruntime.Object{
		ns("apps", nil),
		svc("apps", "a", appSel("web"), sport("http", 80, intstr.FromInt32(8080))),
		slice("apps", "a", "a-1", "http", 8080, nil, "10.0.0.1"),
		svc("apps", "b", appSel("web"), sport("http", 81, intstr.FromInt32(8080))),
		slice("apps", "b", "b-1", "http", 8080, nil, "10.0.0.1"),
		svc("apps", "c", appSel("web"), sport("metrics", 9100, intstr.FromInt32(9100))),
		slice("apps", "c", "c-1", "metrics", 9100, nil, "10.0.0.1"),
	}
	got, err := started(t, objs...).Resolve([]Entry{svcEntry("apps", "a", 0), svcEntry("apps", "b", 0), svcEntry("apps", "c", 0)})
	if err != nil {
		t.Fatal(err)
	}
	want := []Rule{rule("apps", "a", appSel("web"), 80, 8080), rule("apps", "c", appSel("web"), 9100, 9100)}
	if !reflect.DeepEqual(got.Rules, want) {
		t.Errorf("rules = %+v, want %+v", got.Rules, want)
	}
}

// TestResolveOnePortOfMany: a Service entry naming one port gives that
// port's rule only, and one for every port gives each selectable one.
func TestResolveOnePortOfMany(t *testing.T) {
	objs := []k8sruntime.Object{
		ns("apps", nil),
		svc("apps", "web", appSel("web"), sport("http", 80, intstr.FromInt32(8080)), sport("metrics", 9100, intstr.FromInt32(9100))),
		slice("apps", "web", "web-1", "http", 8080, nil, "10.0.0.1"),
		slice("apps", "web", "web-2", "metrics", 9100, nil, "10.0.0.1"),
	}
	d := started(t, objs...)
	one, err := d.Resolve([]Entry{svcEntry("apps", "web", 9100)})
	if err != nil {
		t.Fatal(err)
	}
	if want := []Rule{rule("apps", "web", appSel("web"), 9100, 9100)}; !reflect.DeepEqual(one.Rules, want) {
		t.Errorf("one port: rules = %+v, want %+v", one.Rules, want)
	}
	all, _ := d.Resolve([]Entry{svcEntry("apps", "web", 0)})
	if len(all.Rules) != 2 {
		t.Errorf("every port: %d rules, want 2", len(all.Rules))
	}
}

// TestResolveCapsAt64: past MaxRules the rules are taken in namespace,
// Service and port order and the rest are reported.
func TestResolveCapsAt64(t *testing.T) {
	objs := []k8sruntime.Object{ns("big", nil), ns("aaa", nil)}
	for i := range 70 {
		name := fmt.Sprintf("s%03d", i)
		objs = append(objs, svc("big", name, appSel(name), sport("http", 80, intstr.FromInt32(8080))),
			slice("big", name, name+"-1", "http", 8080, nil, fmt.Sprintf("10.1.0.%d", i)))
	}
	objs = append(objs, svc("aaa", "first", appSel("first"), sport("http", 80, intstr.FromInt32(80))),
		slice("aaa", "first", "first-1", "http", 80, nil, "10.2.0.1"))
	entries := []Entry{svcEntry("aaa", "first", 0)}
	for i := range 70 {
		entries = append(entries, svcEntry("big", fmt.Sprintf("s%03d", i), 0))
	}
	got, err := started(t, objs...).Resolve(entries)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rules) != MaxRules || len(got.OverCap) != 71-MaxRules {
		t.Fatalf("rules %d, over cap %d; want %d and %d", len(got.Rules), len(got.OverCap), MaxRules, 71-MaxRules)
	}
	if got.Rules[0].Namespace != "aaa" || got.Rules[1].Service != "s000" || got.Rules[63].Service != "s062" {
		t.Errorf("first rules %s/%s, %s; last kept %s; want aaa/first, s000, s062", got.Rules[0].Namespace, got.Rules[0].Service, got.Rules[1].Service, got.Rules[63].Service)
	}
	if got.OverCap[0].Service != "s063" || got.OverCap[6].Service != "s069" {
		t.Errorf("over cap from %s to %s, want s063 to s069", got.OverCap[0].Service, got.OverCap[6].Service)
	}
}

// TestResolveFollowsTheCluster: a Service added to an allowed namespace is
// in the next resolution, and one that has gone is skipped.
func TestResolveFollowsTheCluster(t *testing.T) {
	objs := []k8sruntime.Object{
		ns("media", nil),
		svc("media", "tv", appSel("tv"), sport("http", 8989, intstr.FromInt32(8989))),
		slice("media", "tv", "tv-1", "http", 8989, nil, "10.0.0.1"),
	}
	s := snapshotOf(objs...)
	if got := s.resolve([]Entry{svcEntry("media", "tv", 0), svcEntry("media", "movies", 0)}); len(got.Rules) != 1 || len(got.Skipped) != 1 || got.Skipped[0].Reason != ReasonNotFound {
		t.Fatalf("before: %+v", got)
	}
	objs = append(objs, svc("media", "movies", appSel("movies"), sport("http", 7878, intstr.FromInt32(7878))),
		slice("media", "movies", "movies-1", "http", 7878, nil, "10.0.0.2"))
	if got := snapshotOf(objs...).resolve([]Entry{svcEntry("media", "tv", 0), svcEntry("media", "movies", 0)}); len(got.Rules) != 2 || len(got.Skipped) != 0 {
		t.Fatalf("after: %+v", got)
	}
}

func TestEntryString(t *testing.T) {
	for e, want := range map[Entry]string{
		clusterEntry():                "whole cluster",
		nsEntry("media"):              "namespace media",
		svcEntry("media", "tv", 0):    "service media/tv",
		svcEntry("media", "tv", 8989): "service media/tv:8989",
	} {
		if got := e.String(); got != want {
			t.Errorf("%#v.String() = %q, want %q", e, got, want)
		}
	}
	for _, r := range append(Reasons, ReasonNotFound, ReasonNothingSelectable) {
		if r.EntryText() == "" {
			t.Errorf("reason %q has no text", r)
		}
	}
}

// snapshotOf is a snapshot holding objs, built by hand.
func snapshotOf(objs ...k8sruntime.Object) snapshot {
	var s snapshot
	for _, o := range objs {
		switch v := o.(type) {
		case *corev1.Namespace:
			s.ns = append(s.ns, v)
		case *corev1.Service:
			s.svcs = append(s.svcs, v)
		case *discoveryv1.EndpointSlice:
			s.slices = append(s.slices, v)
		case *corev1.Node:
			s.nodes = append(s.nodes, v)
		}
	}
	return s
}

// TestHandWrittenSliceIgnored: an EndpointSlice carrying a Service's name
// label but not written by the EndpointSlice controller adds no target port.
func TestHandWrittenSliceIgnored(t *testing.T) {
	forged := slice("apps", "web", "web-forged", "http", 22, nil, "10.0.0.9")
	forged.Labels[discoveryv1.LabelManagedBy] = "someone-else"
	unlabelled := slice("apps", "web", "web-bare", "http", 2222, nil, "10.0.0.8")
	delete(unlabelled.Labels, discoveryv1.LabelManagedBy)
	d := started(t,
		ns("apps", nil),
		svc("apps", "web", appSel("web"), sport("http", 80, intstr.FromString("http"))),
		slice("apps", "web", "web-1", "http", 8080, nil, "10.0.0.1"),
		forged, unlabelled,
	)
	res, err := d.Resolve([]Entry{svcEntry("apps", "web", 0)})
	if err != nil {
		t.Fatal(err)
	}
	if want := []Rule{rule("apps", "web", appSel("web"), 80, 8080)}; !reflect.DeepEqual(res.Rules, want) {
		t.Errorf("rules = %+v, want only the controller's slice: %+v", res.Rules, want)
	}
}

// TestResolveClusterExceptList: the whole-cluster rule's NotIn list holds
// every exact floor name, every live namespace matching a floor prefix, and
// every hidden namespace, sorted and without repeats; a namespace that is
// neither is not in it.
func TestResolveClusterExceptList(t *testing.T) {
	d := started(t, fixture()...)
	got, err := d.Resolve([]Entry{clusterEntry()})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rules) != 1 || !got.Rules[0].Cluster || got.Rules[0].Namespace != "" || got.Rules[0].Port != 0 || got.Rules[0].Selector != nil {
		t.Fatalf("rules = %+v, want one cluster rule", got.Rules)
	}
	except := got.Rules[0].Except
	in := map[string]bool{}
	for _, n := range except {
		if in[n] {
			t.Errorf("%s is in the except list twice", n)
		}
		in[n] = true
	}
	for _, n := range Floor() {
		if !in[n] {
			t.Errorf("floor name %s is not in the except list %v", n, except)
		}
	}
	for _, n := range []string{"huddle-go-dev", "private"} { // a live prefix match, a hidden namespace
		if !in[n] {
			t.Errorf("%s is not in the except list %v", n, except)
		}
	}
	for _, n := range []string{"media", "monitoring", "empty"} {
		if in[n] {
			t.Errorf("%s is in the except list %v", n, except)
		}
	}
	if !slices.IsSorted(except) {
		t.Errorf("except list is not sorted: %v", except)
	}
}

// TestResolveClusterExceptNeverEmpty: with no namespace in the cache at all
// the list still holds every exact floor name.
func TestResolveClusterExceptNeverEmpty(t *testing.T) {
	got := snapshotOf().resolve([]Entry{clusterEntry()})
	if len(got.Rules) != 1 || !slices.Equal(got.Rules[0].Except, slices.Sorted(slices.Values(Floor()))) {
		t.Errorf("rules = %+v, want one cluster rule excepting exactly the floor names", got.Rules)
	}
}

// TestResolveClusterCoversTheRest: a cluster rule drops the Service and
// namespace rules it reaches, keeps its own place in the cap, and counts as
// one rule.
func TestResolveClusterCoversTheRest(t *testing.T) {
	d := started(t, fixture()...)
	got, err := d.Resolve([]Entry{svcEntry("media", "tv", 0), nsEntry("media"), clusterEntry(), nsEntry("empty")})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rules) != 1 || !got.Rules[0].Cluster || len(got.Skipped) != 0 {
		t.Errorf("rules = %+v skipped = %+v, want only the cluster rule", got.Rules, got.Skipped)
	}
}

// TestResolveWholeNamespaceDropsItsServices: a Service rule inside a
// namespace that has a whole-namespace rule adds nothing; one in another
// namespace stays.
func TestResolveWholeNamespaceDropsItsServices(t *testing.T) {
	d := started(t, fixture()...)
	got, err := d.Resolve([]Entry{svcEntry("media", "tv", 0), svcEntry("monitoring", "prom", 0), nsEntry("media")})
	if err != nil {
		t.Fatal(err)
	}
	want := []Rule{wholeRule("media"), rule("monitoring", "prom", appSel("prom"), 9090, 9090)}
	if !reflect.DeepEqual(got.Rules, want) {
		t.Errorf("rules = %+v, want %+v", got.Rules, want)
	}
}

// TestResolveWholeNamespaceIsOneRule: a namespace of 70 Services is one
// rule against the cap, not 70.
func TestResolveWholeNamespaceIsOneRule(t *testing.T) {
	objs := []k8sruntime.Object{ns("big", nil)}
	for i := range 70 {
		name := fmt.Sprintf("s%03d", i)
		objs = append(objs, svc("big", name, appSel(name), sport("http", 80, intstr.FromInt32(8080))),
			slice("big", name, name+"-1", "http", 8080, nil, fmt.Sprintf("10.1.0.%d", i)))
	}
	got, err := started(t, objs...).Resolve([]Entry{nsEntry("big")})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Rules, []Rule{wholeRule("big")}) || len(got.OverCap) != 0 {
		t.Errorf("rules = %+v over cap = %+v, want one whole-namespace rule", got.Rules, got.OverCap)
	}
}

// TestRuleKeysAreDistinct: the three shapes never share a dedupe key, even
// for a namespace called cluster, and one namespace's rule is not another's.
func TestRuleKeysAreDistinct(t *testing.T) {
	keys := map[string]string{}
	for name, r := range map[string]Rule{
		"cluster":             {Cluster: true},
		"whole cluster-named": wholeRule("cluster"),
		"whole media":         wholeRule("media"),
		"whole tools":         wholeRule("tools"),
		"service":             rule("media", "tv", appSel("tv"), 8989, 8989),
	} {
		if other, dup := keys[r.key()]; dup {
			t.Errorf("%s and %s share the key %q", name, other, r.key())
		}
		keys[r.key()] = name
	}
}
