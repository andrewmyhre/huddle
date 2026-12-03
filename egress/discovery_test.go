package egress

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
)

// The fixture is the media namespace as measured on the live cluster on
// 2026-11-19: tv, movies and lidarr select app.kubernetes.io/name=<name>
// and their pods declare no containerPort (so the Service's numeric
// targetPort is what the EndpointSlice carries); seerr's targetPort is the
// name "http", which its containerPort 5055 resolves; jellyfin runs with
// hostNetwork: true, so its backend's address is the node's. Around it, one
// Service or namespace per reason and per hiding rule.

const nodeIP = "192.168.77.10"

func ns(name string, lbls map[string]string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: lbls}}
}

func svc(namespace, name string, sel map[string]string, ports ...corev1.ServicePort) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       corev1.ServiceSpec{Selector: sel, Ports: ports},
	}
}

func appSel(name string) map[string]string { return map[string]string{"app.kubernetes.io/name": name} }

func sport(name string, port int32, target intstr.IntOrString) corev1.ServicePort {
	return corev1.ServicePort{Name: name, Port: port, Protocol: corev1.ProtocolTCP, TargetPort: target}
}

// slice is an EndpointSlice of service with one port and one endpoint per
// address; ready nil leaves the condition unset.
func slice(namespace, service, sliceName, portName string, port int32, ready *bool, addrs ...string) *discoveryv1.EndpointSlice {
	tcp := corev1.ProtocolTCP
	es := &discoveryv1.EndpointSlice{
		ObjectMeta:  metav1.ObjectMeta{Namespace: namespace, Name: sliceName, Labels: map[string]string{discoveryv1.LabelServiceName: service, discoveryv1.LabelManagedBy: sliceController}},
		AddressType: discoveryv1.AddressTypeIPv4,
		Ports:       []discoveryv1.EndpointPort{{Name: &portName, Port: &port, Protocol: &tcp}},
	}
	for _, a := range addrs {
		es.Endpoints = append(es.Endpoints, discoveryv1.Endpoint{Addresses: []string{a}, Conditions: discoveryv1.EndpointConditions{Ready: ready}})
	}
	return es
}

// udpSlice is es with its port's protocol UDP.
func udpSlice(es *discoveryv1.EndpointSlice) *discoveryv1.EndpointSlice {
	udp := corev1.ProtocolUDP
	es.Ports[0].Protocol = &udp
	return es
}

func ptr[T any](v T) *T { return &v }

func node(name, addr string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: map[string]string{"big": "x"},
			Labels: map[string]string{"kubernetes.io/hostname": name}, ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "kubelet"}}},
		Status: corev1.NodeStatus{
			Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: addr}, {Type: corev1.NodeHostName, Address: name}},
			Images:    []corev1.ContainerImage{{Names: []string{"img"}}},
		},
	}
}

func fixture() []k8sruntime.Object {
	yes, no := ptr(true), ptr(false)
	udp := corev1.ServicePort{Name: "dns", Port: 53, Protocol: corev1.ProtocolUDP, TargetPort: intstr.FromInt32(53)}
	external := svc("media", "upstream", nil, sport("https", 443, intstr.FromInt32(443)))
	external.Spec.Type = corev1.ServiceTypeExternalName
	external.Spec.ExternalName = "example.com"
	hiddenSvc := svc("media", "admin", appSel("admin"), sport("http", 9000, intstr.FromInt32(9000)))
	hiddenSvc.Labels = map[string]string{HiddenLabel: HiddenValue}
	notHidden := svc("media", "bazarr", appSel("bazarr"), sport("http", 6767, intstr.FromInt32(6767)))
	notHidden.Labels = map[string]string{HiddenLabel: "false"}
	return []k8sruntime.Object{
		node("node-a", nodeIP),
		ns("media", nil),
		ns("monitoring", map[string]string{HiddenLabel: "yes"}), // not "true": visible
		ns("empty", nil),
		ns("private", map[string]string{HiddenLabel: HiddenValue}),
		ns("kube-system", nil),
		ns("ingress-nginx", map[string]string{HiddenLabel: "false"}), // a label cannot lift the floor
		ns("huddle-go-dev", nil),

		svc("media", "tv", appSel("tv"), sport("http", 8989, intstr.FromInt32(8989))),
		slice("media", "tv", "tv-abc", "http", 8989, yes, "10.244.0.11"),
		svc("media", "movies", appSel("movies"), sport("http", 7878, intstr.FromInt32(7878))),
		slice("media", "movies", "movies-abc", "http", 7878, nil, "10.244.0.12"), // ready unset counts as ready
		svc("media", "lidarr", appSel("lidarr"), sport("http", 8686, intstr.FromInt32(8686))),
		slice("media", "lidarr", "lidarr-abc", "http", 8686, yes, "10.244.0.13"),
		svc("media", "seerr", appSel("seerr"), sport("http", 5055, intstr.FromString("http"))),
		slice("media", "seerr", "seerr-abc", "http", 5055, yes, "10.244.0.14"),
		svc("media", "jellyfin", appSel("jellyfin"), sport("http", 8096, intstr.FromInt32(8096))),
		slice("media", "jellyfin", "jellyfin-abc", "http", 8096, yes, nodeIP),
		external,
		hiddenSvc,
		slice("media", "admin", "admin-abc", "http", 9000, yes, "10.244.0.15"),
		notHidden,
		slice("media", "bazarr", "bazarr-abc", "http", 6767, yes, "10.244.0.16"),

		svc("monitoring", "dns", appSel("coredns"), udp),
		udpSlice(slice("monitoring", "dns", "dns-abc", "dns", 53, yes, "10.244.0.20")),
		// Every backend not ready: nothing resolves the port.
		svc("monitoring", "grafana", appSel("grafana"), sport("http", 80, intstr.FromString("http"))),
		slice("monitoring", "grafana", "grafana-abc", "http", 3000, no, "10.244.0.21"),
		// Two ready backends on different ports.
		svc("monitoring", "loki", appSel("loki"), sport("http", 3100, intstr.FromString("http"))),
		slice("monitoring", "loki", "loki-a", "http", 3100, yes, "10.244.0.22"),
		slice("monitoring", "loki", "loki-b", "http", 3101, yes, "10.244.0.23"),
		// Two ports, one resolved, and a slice port of another name that
		// must not resolve the second.
		svc("monitoring", "prom", appSel("prom"), sport("web", 9090, intstr.FromInt32(9090)), sport("grpc", 10901, intstr.FromInt32(10901))),
		slice("monitoring", "prom", "prom-abc", "web", 9090, yes, "10.244.0.24"),

		// A stale slice whose port has the Service port's name but another
		// protocol does not resolve it.
		svc("monitoring", "stale", appSel("stale"), sport("http", 8080, intstr.FromInt32(8080))),
		udpSlice(slice("monitoring", "stale", "stale-abc", "http", 8080, yes, "10.244.0.25")),
		// A slice for a Service of the same name in another namespace is
		// not lidarr's.
		slice("private", "lidarr", "lidarr-other", "http", 1234, yes, "10.244.0.31"),

		svc("private", "vault", appSel("vault"), sport("http", 8200, intstr.FromInt32(8200))),
		slice("private", "vault", "vault-abc", "http", 8200, yes, "10.244.0.30"),
		svc("kube-system", "kube-dns", map[string]string{"k8s-app": "kube-dns"}, sport("dns-tcp", 53, intstr.FromInt32(53))),
		slice("kube-system", "kube-dns", "kube-dns-abc", "dns-tcp", 53, yes, "10.244.0.2"),
		svc("ingress-nginx", "controller", appSel("ingress-nginx"), sport("http", 80, intstr.FromInt32(80))),
		slice("ingress-nginx", "controller", "controller-abc", "http", 80, yes, "10.244.0.3"),
		svc("huddle-go-dev", "huddle-go-api", appSel("huddle-go-api"), sport("http", 80, intstr.FromInt32(8080))),
		slice("huddle-go-dev", "huddle-go-api", "api-abc", "http", 8080, yes, "10.244.0.4"),
	}
}

// started is discovery over a fake cluster holding objs, synced.
func started(t *testing.T, objs ...k8sruntime.Object) *Discovery {
	t.Helper()
	d := New(fake.NewClientset(objs...), nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d.Start(ctx)
	deadline := time.Now().Add(10 * time.Second)
	for !d.Synced() {
		if time.Now().After(deadline) {
			t.Fatal("discovery did not sync in 10s")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return d
}

func tcpPort(name string, port, target int32, why Reason) Port {
	return Port{Name: name, Port: port, Protocol: "TCP", TargetPort: target, Reason: why}
}

func TestDiscoveryListsTheMediaNamespace(t *testing.T) {
	d := started(t, fixture()...)
	got, err := d.Namespaces()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, n := range got {
		names = append(names, n.Name)
	}
	// Not private (hidden), not kube-system, ingress-nginx or huddle-go-dev
	// (the floor, whatever their labels); empty is listed with no Services.
	if want := []string{"empty", "media", "monitoring"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("namespaces = %v, want %v", names, want)
	}
	if len(got[0].Services) != 0 || got[0].Services == nil {
		t.Errorf("empty's services = %#v, want an empty, non-nil list", got[0].Services)
	}
	ports := map[string][]Port{}
	var order []string
	for _, n := range got[1:] {
		for _, s := range n.Services {
			ports[n.Name+"/"+s.Name] = s.Ports
			order = append(order, n.Name+"/"+s.Name)
		}
	}
	want := map[string][]Port{
		"media/tv":           {tcpPort("http", 8989, 8989, "")},
		"media/movies":       {tcpPort("http", 7878, 7878, "")},
		"media/lidarr":       {tcpPort("http", 8686, 8686, "")},
		"media/seerr":        {tcpPort("http", 5055, 5055, "")},
		"media/jellyfin":     {tcpPort("http", 8096, 8096, ReasonHostNetwork)},
		"media/upstream":     {tcpPort("https", 443, 0, ReasonNoSelector)},
		"media/bazarr":       {tcpPort("http", 6767, 6767, "")},
		"monitoring/dns":     {{Name: "dns", Port: 53, Protocol: "UDP", TargetPort: 53, Reason: ReasonNotTCP}},
		"monitoring/grafana": {tcpPort("http", 80, 0, ReasonTargetPortUnresolved)},
		"monitoring/loki":    {tcpPort("http", 3100, 0, ReasonTargetPortUnresolved)},
		"monitoring/prom":    {tcpPort("web", 9090, 9090, ""), tcpPort("grpc", 10901, 0, ReasonTargetPortUnresolved)},
		"monitoring/stale":   {tcpPort("http", 8080, 0, ReasonTargetPortUnresolved)},
	}
	if !reflect.DeepEqual(ports, want) {
		t.Errorf("ports =\n%v\nwant\n%v", ports, want)
	}
	// By namespace then Service name; media/admin is hidden.
	wantOrder := []string{"media/bazarr", "media/jellyfin", "media/lidarr", "media/movies", "media/seerr", "media/tv", "media/upstream",
		"monitoring/dns", "monitoring/grafana", "monitoring/loki", "monitoring/prom", "monitoring/stale"}
	if !reflect.DeepEqual(order, wantOrder) {
		t.Errorf("order = %v, want %v", order, wantOrder)
	}
	for _, n := range got {
		for _, s := range n.Services {
			if s.Name == "tv" && (s.Type != "ClusterIP" || !reflect.DeepEqual(s.Selector, appSel("tv"))) {
				t.Errorf("tv = %+v, want ClusterIP with its selector", s)
			}
		}
	}
}

func TestDiscoveryLookupReportsFloorAndHidden(t *testing.T) {
	d := started(t, fixture()...)
	for _, c := range []struct {
		ns, name string
		found    bool
		why      Reason
	}{
		{"media", "tv", true, ""},
		{"media", "jellyfin", true, ReasonHostNetwork},
		{"media", "admin", true, ReasonHidden},
		{"private", "vault", true, ReasonHidden},
		{"kube-system", "kube-dns", true, ReasonFloor},
		{"ingress-nginx", "controller", true, ReasonFloor},
		{"huddle-go-dev", "huddle-go-api", true, ReasonFloor},
		{"media", "gone", false, ""},
		{"nowhere", "tv", false, ""},
	} {
		s, found, err := d.Lookup(c.ns, c.name)
		if err != nil {
			t.Fatal(err)
		}
		if found != c.found {
			t.Errorf("Lookup(%s, %s) found = %v, want %v", c.ns, c.name, found, c.found)
			continue
		}
		if !found {
			continue
		}
		if len(s.Ports) != 1 || s.Ports[0].Reason != c.why {
			t.Errorf("Lookup(%s, %s) ports = %+v, want one with reason %q", c.ns, c.name, s.Ports, c.why)
		}
	}
	// The selector handed out is a copy: changing it leaves the cache alone.
	s, _, _ := d.Lookup("media", "tv")
	s.Selector["app.kubernetes.io/name"] = "changed"
	if again, _, _ := d.Lookup("media", "tv"); !reflect.DeepEqual(again.Selector, appSel("tv")) {
		t.Errorf("tv selector after a caller changed its copy = %v, want the cache unchanged", again.Selector)
	}
	// The floor wins over hidden, and both over the port's own reasons.
	hiddenFloor := svc("kube-system", "x", nil, corev1.ServicePort{Name: "u", Port: 1, Protocol: corev1.ProtocolUDP})
	hiddenFloor.Labels = map[string]string{HiddenLabel: HiddenValue}
	d = started(t, ns("kube-system", nil), hiddenFloor)
	if s, _, _ := d.Lookup("kube-system", "x"); s.Ports[0].Reason != ReasonFloor {
		t.Errorf("hidden floor UDP Service reason = %q, want floor", s.Ports[0].Reason)
	}
}

func TestDiscoveryNotSyncedUntilStarted(t *testing.T) {
	d := New(fake.NewClientset(fixture()...), nil)
	if d.Synced() {
		t.Fatal("Synced before Start")
	}
	if _, err := d.Namespaces(); !errors.Is(err, ErrNotSynced) {
		t.Errorf("Namespaces before Start = %v, want ErrNotSynced", err)
	}
	if _, _, err := d.Lookup("media", "tv"); !errors.Is(err, ErrNotSynced) {
		t.Errorf("Lookup before Start = %v, want ErrNotSynced", err)
	}
}

// A Service added after the first list is seen: the informers watch.
func TestDiscoverySeesLaterServices(t *testing.T) {
	client := fake.NewClientset(ns("media", nil), node("n", nodeIP))
	d := New(client, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.Start(ctx)
	for !d.Synced() {
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := client.CoreV1().Services("media").Create(ctx, svc("media", "tv", appSel("tv"), sport("http", 8989, intstr.FromInt32(8989))), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, _ := d.Namespaces()
		if len(got) == 1 && len(got[0].Services) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("namespaces = %+v, want media/tv after its create", got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSlimKeepsOnlyWhatDiscoveryReads(t *testing.T) {
	out, err := slim(node("n", nodeIP))
	if err != nil {
		t.Fatal(err)
	}
	n := out.(*corev1.Node)
	if n.Name != "n" || len(n.Status.Addresses) != 2 || n.Status.Images != nil ||
		n.Annotations != nil || n.Labels != nil || n.ManagedFields != nil {
		t.Errorf("slim node = %+v, want its name and addresses only", n)
	}
	s := svc("media", "tv", appSel("tv"))
	s.Annotations = map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "{}"}
	s.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "kubectl"}}
	s.Labels = map[string]string{HiddenLabel: HiddenValue}
	out, _ = slim(s)
	got := out.(*corev1.Service)
	if got.Annotations != nil || got.ManagedFields != nil || got.Labels[HiddenLabel] != HiddenValue || got.Spec.Selector == nil {
		t.Errorf("slim service = %+v, want labels and spec kept, annotations and managed fields dropped", got.ObjectMeta)
	}
}

func TestFloorAndReasons(t *testing.T) {
	want := []string{"kube-system", "kube-public", "kube-node-lease", "ingress-nginx",
		"registry", "woodpecker", "argocd", "longhorn-system", "crossplane-system", "cilium-secrets", "common-secrets", "pai"}
	if got := Floor(); !reflect.DeepEqual(got, want) {
		t.Errorf("Floor() = %v, want the ADR's %v", got, want)
	}
	if got := FloorPrefixes(); !reflect.DeepEqual(got, []string{"huddle", "proj-"}) {
		t.Errorf("FloorPrefixes() = %v, want [huddle proj-]", got)
	}
	f, fp := Floor(), FloorPrefixes()
	f[0], fp[0] = "x", "x"
	for _, ns := range append(want,
		// By prefix: the old Huddle, every huddle-go namespace, and the old
		// Huddle's per-project namespaces.
		"huddle", "huddle-1812", "huddle-test", "huddle-go-dev", "huddle-go-prod", "huddle-go-agents",
		"huddle-go-prod-agents", "huddle-go-test", "proj-", "proj-media", "proj-0b6c2a1e") {
		if !InFloor(ns) {
			t.Errorf("InFloor(%q) = false, want true", ns)
		}
	}
	// Near misses: a prefix's shorter or altered form, and the exact names
	// matched exactly, not as prefixes or substrings.
	for _, ns := range []string{"", "media", "huddl", "hudd1e", "my-huddle", "projx", "proj", "project-a", "xproj-a",
		"pai-media", "pai2", "registry2", "woodpecker-ci", "argocd-apps", "kube-systems", "ingress-nginx-2", "common-secretsx"} {
		if InFloor(ns) {
			t.Errorf("InFloor(%q) = true, want false", ns)
		}
	}
	for _, r := range Reasons {
		if r.Text() == "" {
			t.Errorf("reason %q has no text", r)
		}
	}
	if Reason("").Text() != "" || !slices.Contains(Reasons, ReasonHostNetwork) {
		t.Error("the empty reason has text, or Reasons is incomplete")
	}
}

// TestDiscoveryNodeIPs: InternalIP and ExternalIP of every node, sorted and
// distinct; a hostname address is not an IP; not synced is an error.
func TestDiscoveryNodeIPs(t *testing.T) {
	d := New(fake.NewClientset(), nil)
	if _, err := d.NodeIPs(); !errors.Is(err, ErrNotSynced) {
		t.Errorf("before Start: err = %v, want ErrNotSynced", err)
	}
	n2 := node("n2", "192.168.77.67")
	n2.Status.Addresses = append(n2.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeExternalIP, Address: "203.0.113.5"},
		corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: "192.168.77.10"})
	d = started(t, node("n1", nodeIP), n2)
	got, err := d.NodeIPs()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"192.168.77.10", "192.168.77.67", "203.0.113.5"}; !reflect.DeepEqual(got, want) {
		t.Errorf("NodeIPs = %v, want %v", got, want)
	}
}
