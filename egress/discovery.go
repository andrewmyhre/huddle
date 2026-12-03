package egress

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	discoverylisters "k8s.io/client-go/listers/discovery/v1"
	"k8s.io/client-go/tools/cache"
)

// Reason is why a Service port is not selectable, or why a target is not
// offered at all. The empty Reason means selectable.
type Reason string

// The reasons, in the order they are checked: the first that applies is
// the one reported.
const (
	// ReasonFloor: the namespace is in the hard floor.
	ReasonFloor Reason = "floor"
	// ReasonHidden: the namespace or the Service carries HiddenLabel.
	ReasonHidden Reason = "hidden"
	// ReasonNoSelector: spec.selector is empty (manual Endpoints,
	// ExternalName), so no pod rule can name the backends.
	ReasonNoSelector Reason = "no_selector"
	// ReasonNotTCP: the port is UDP or SCTP.
	ReasonNotTCP Reason = "not_tcp"
	// ReasonTargetPortUnresolved: the EndpointSlices do not give exactly
	// one numeric target port for this Service port, because no backend is
	// ready or the backends differ.
	ReasonTargetPortUnresolved Reason = "target_port_unresolved"
	// ReasonHostNetwork: a backend's address is a node's, so the backend
	// runs on the host network and a pod selector cannot reach it.
	ReasonHostNetwork Reason = "host_network"
	// ReasonCore: a floor grant was asked for a namespace in the core
	// (huddle-go*, proj-*, cilium-secrets, common-secrets), which is never
	// grantable (IMM-2914).
	ReasonCore Reason = "core"
	// ReasonNotFloor: a floor grant was asked for a namespace that is not in
	// the floor; an ordinary entry is the way to allow it.
	ReasonNotFloor Reason = "not_floor"
)

// Reasons are every Reason, in check order.
var Reasons = []Reason{ReasonFloor, ReasonHidden, ReasonNoSelector, ReasonNotTCP, ReasonTargetPortUnresolved, ReasonHostNetwork, ReasonCore, ReasonNotFloor}

// Text is what the Network tab shows beside an unselectable row (ADR 0002,
// 3.1).
func (r Reason) Text() string {
	switch r {
	case ReasonFloor:
		return "is in the protected floor, which no allow-list entry can name (only the global Admin can grant a project one of its namespaces or Services, and never the core)"
	case ReasonCore:
		return "is in the core (Huddle Go's own namespaces, other projects' namespaces and the secret namespaces), which no project may ever reach"
	case ReasonNotFloor:
		return "is not in the protected floor, so it needs no grant"
	case ReasonHidden:
		return `is hidden by the label huddle-go/hidden: "true"`
	case ReasonNoSelector:
		return "has no selector, so no pod rule can name its backends"
	case ReasonNotTCP:
		return "only TCP is supported"
	case ReasonTargetPortUnresolved:
		return "its target port is not resolved (no ready backend) or differs between backends"
	case ReasonHostNetwork:
		return "runs on the host network; a pod selector cannot reach it"
	}
	return ""
}

// Port is one port of a Service, as discovery sees it.
type Port struct {
	// Name is the Service port's name, empty for a single unnamed port.
	Name string
	// Port is the Service's own port number.
	Port int32
	// Protocol is TCP, UDP or SCTP (TCP when the Service leaves it unset).
	Protocol string
	// TargetPort is the backends' numeric port, the one a rule must carry,
	// and 0 when it is not resolved.
	TargetPort int32
	// Reason is why the port cannot be selected; empty when it can.
	Reason Reason
}

// Selectable reports whether a rule could reach this port.
func (p Port) Selectable() bool { return p.Reason == "" }

// Service is one Service, as discovery sees it.
type Service struct {
	Namespace string
	Name      string
	// Type is the Service's spec.type (ClusterIP when unset).
	Type string
	// Selector is a copy of the Service's spec.selector, what a rule copies
	// as its podSelector; never the informer cache's own map.
	Selector map[string]string
	Ports    []Port
}

// Namespace is one namespace outside the floor and not hidden, with its
// Services that are not hidden. Every listed namespace may be selected; a
// namespace entry allows every selectable Service port in it.
type Namespace struct {
	Name     string
	Services []Service
}

// ErrNotSynced is returned while the informers have not finished their
// first list.
var ErrNotSynced = errors.New("egress discovery has not finished reading the cluster")

// Discovery keeps the cluster's namespaces, Services, EndpointSlices and
// nodes in shared informers (ADR 0002, 3.1). Informers rather than a list
// per request: the launch path (IMM-2464) reads it on every conversation
// launch, and four cluster-wide lists per launch would cost the API server
// more than one watch each; the ClusterRole grants list and watch and
// nothing else, so there is no get to fall back on. The cache holds no
// managed fields or annotations, and of each node only its name, uid,
// resource version and addresses.
type Discovery struct {
	factory    informers.SharedInformerFactory
	namespaces corelisters.NamespaceLister
	services   corelisters.ServiceLister
	slices     discoverylisters.EndpointSliceLister
	nodes      corelisters.NodeLister
	synced     []cache.InformerSynced
	log        *zap.Logger
	// staleOnce logs, once, a watch failing after the first sync: the cache
	// then stops following the cluster while still answering.
	staleOnce sync.Once
}

// resync is the informers' resync period: none, since nothing here acts on
// an object, it only reads the cache.
const resync time.Duration = 0

// New returns discovery over client. Nothing is read until Start.
func New(client kubernetes.Interface, log *zap.Logger) *Discovery {
	if log == nil {
		log = zap.NewNop()
	}
	f := informers.NewSharedInformerFactoryWithOptions(client, resync, informers.WithTransform(slim))
	d := &Discovery{
		factory:    f,
		namespaces: f.Core().V1().Namespaces().Lister(),
		services:   f.Core().V1().Services().Lister(),
		slices:     f.Discovery().V1().EndpointSlices().Lister(),
		nodes:      f.Core().V1().Nodes().Lister(),
		log:        log,
	}
	for _, inf := range []cache.SharedIndexInformer{
		f.Core().V1().Namespaces().Informer(),
		f.Core().V1().Services().Informer(),
		f.Discovery().V1().EndpointSlices().Informer(),
		f.Core().V1().Nodes().Informer(),
	} {
		d.synced = append(d.synced, inf.HasSynced)
		_ = inf.SetWatchErrorHandlerWithContext(d.watchError)
	}
	return d
}

// slim is the informers' transform: it drops what discovery never reads,
// so the cache stays small on a cluster with many objects.
func slim(obj any) (any, error) {
	if n, ok := obj.(*corev1.Node); ok {
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: n.Name, UID: n.UID, ResourceVersion: n.ResourceVersion},
			Status:     corev1.NodeStatus{Addresses: n.Status.Addresses},
		}, nil
	}
	if m, err := meta.Accessor(obj); err == nil {
		m.SetManagedFields(nil)
		m.SetAnnotations(nil)
	}
	return obj, nil
}

// watchError is the informers' watch error handler: the default one (log
// and retry), plus one loud error the first time a watch fails after the
// first sync, for example because the ClusterRole was removed, since the
// cache keeps answering with what it last saw.
func (d *Discovery) watchError(ctx context.Context, r *cache.Reflector, err error) {
	if d.Synced() {
		d.staleOnce.Do(func() {
			d.log.Error("egress discovery lost its watch after syncing; discovered Services may be stale until it recovers (is the egress discovery ClusterRole still bound?)", zap.Error(err))
		})
	}
	cache.DefaultWatchErrorHandler(ctx, r, err)
}

// Start starts the informers; they stop with ctx. It returns at once. It
// logs once when the first list is done, and the informers keep retrying a
// list the ClusterRole does not allow.
func (d *Discovery) Start(ctx context.Context) {
	d.factory.Start(ctx.Done())
	go func() {
		if cache.WaitForCacheSync(ctx.Done(), d.synced...) {
			d.log.Info("egress discovery has read the cluster")
		}
	}()
}

// Synced reports whether every informer has finished its first list.
func (d *Discovery) Synced() bool {
	for _, s := range d.synced {
		if !s() {
			return false
		}
	}
	return true
}

// Namespaces is every namespace outside the floor and not hidden, by name,
// with its Services that are not hidden, by name, and each Service's ports
// with their selectability. ErrNotSynced until Synced.
func (d *Discovery) Namespaces() ([]Namespace, error) {
	if !d.Synced() {
		return nil, ErrNotSynced
	}
	s, err := d.snapshot()
	if err != nil {
		return nil, err
	}
	return s.namespaces(), nil
}

// FloorNamespace is one live namespace of the floor, as the global Admin sees
// it when choosing a grant (IMM-2914).
type FloorNamespace struct {
	Name string
	// Core is true for a namespace in the core, which can never be granted.
	// Its Services are not listed.
	Core bool
	// Services are the grantable namespace's Services that are not hidden;
	// always empty for the core.
	Services []Service
}

// FloorNamespaces is every live namespace in the floor, by name: the
// grantable ones with their Services, and the core marked and with none. A
// namespace labelled huddle-go/hidden=true is left out whatever it is.
// ErrNotSynced until Synced.
func (d *Discovery) FloorNamespaces() ([]FloorNamespace, error) {
	if !d.Synced() {
		return nil, ErrNotSynced
	}
	s, err := d.snapshot()
	if err != nil {
		return nil, err
	}
	return s.floorList(), nil
}

// floorList is FloorNamespaces over s.
func (s snapshot) floorList() []FloorNamespace {
	var out []FloorNamespace
	for _, n := range s.floorNamespaces() {
		out = append(out, FloorNamespace{Name: n.Name, Services: n.Services})
	}
	for _, n := range s.ns {
		if InCore(n.Name) && !hidden(n.Labels) {
			out = append(out, FloorNamespace{Name: n.Name, Core: true})
		}
	}
	slices.SortFunc(out, func(a, b FloorNamespace) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// Lookup is one Service, visible or not, with every port's selectability:
// a floor or hidden target reports ReasonFloor or ReasonHidden on every
// port. It is how a stored allow-list entry is checked at launch. found is
// false when the namespace or the Service does not exist.
func (d *Discovery) Lookup(namespace, name string) (svc Service, found bool, err error) {
	if !d.Synced() {
		return Service{}, false, ErrNotSynced
	}
	s, err := d.snapshot()
	if err != nil {
		return Service{}, false, err
	}
	svc, found = s.lookup(namespace, name)
	return svc, found, nil
}

// snapshot copies the listers' current contents.
func (d *Discovery) snapshot() (snapshot, error) {
	var s snapshot
	var err error
	if s.ns, err = d.namespaces.List(labels.Everything()); err != nil {
		return s, err
	}
	if s.svcs, err = d.services.List(labels.Everything()); err != nil {
		return s, err
	}
	if s.slices, err = d.slices.List(labels.Everything()); err != nil {
		return s, err
	}
	if s.nodes, err = d.nodes.List(labels.Everything()); err != nil {
		return s, err
	}
	return s, nil
}

// snapshot is the cluster as discovery read it. Its methods are the whole
// of discovery's logic, so a test can build one by hand.
type snapshot struct {
	ns     []*corev1.Namespace
	svcs   []*corev1.Service
	slices []*discoveryv1.EndpointSlice
	nodes  []*corev1.Node
}

// namespaces is Namespaces over s: every namespace outside the floor.
func (s snapshot) namespaces() []Namespace {
	return s.namespacesWhere(func(name string) bool { return !InFloor(name) })
}

// floorNamespaces is the grantable floor over s: every namespace in the floor
// but not the core, and not hidden, with its Services that are not hidden.
func (s snapshot) floorNamespaces() []Namespace {
	return s.namespacesWhere(Grantable)
}

// namespacesWhere is the visible namespaces keep accepts, with their visible
// Services.
func (s snapshot) namespacesWhere(keep func(name string) bool) []Namespace {
	nodes := s.nodeAddresses()
	byNS := map[string]*Namespace{}
	for _, n := range s.ns {
		if !keep(n.Name) || hidden(n.Labels) {
			continue
		}
		byNS[n.Name] = &Namespace{Name: n.Name, Services: []Service{}}
	}
	for _, svc := range s.svcs {
		ns, ok := byNS[svc.Namespace]
		if !ok || hidden(svc.Labels) {
			continue
		}
		ns.Services = append(ns.Services, s.service(svc, nodes, ""))
	}
	out := make([]Namespace, 0, len(byNS))
	for _, ns := range byNS {
		slices.SortFunc(ns.Services, func(a, b Service) int { return cmp.Compare(a.Name, b.Name) })
		out = append(out, *ns)
	}
	slices.SortFunc(out, func(a, b Namespace) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// lookup is Lookup over s.
func (s snapshot) lookup(namespace, name string) (Service, bool) {
	return s.lookupAs(namespace, name, false)
}

// lookupAs is lookup for a floor grant when granted: a grantable floor
// namespace is then reported like any other (its ports' own reasons), and only
// the core is reported ReasonFloor.
func (s snapshot) lookupAs(namespace, name string, granted bool) (Service, bool) {
	var ns *corev1.Namespace
	for _, n := range s.ns {
		if n.Name == namespace {
			ns = n
		}
	}
	if ns == nil {
		return Service{}, false
	}
	for _, svc := range s.svcs {
		if svc.Namespace != namespace || svc.Name != name {
			continue
		}
		var why Reason
		switch {
		case InCore(namespace) || (InFloor(namespace) && !granted):
			why = ReasonFloor
		case hidden(ns.Labels) || hidden(svc.Labels):
			why = ReasonHidden
		}
		return s.service(svc, s.nodeAddresses(), why), true
	}
	return Service{}, false
}

// nodeAddresses is every address of every node.
func (s snapshot) nodeAddresses() map[string]bool {
	out := map[string]bool{}
	for _, n := range s.nodes {
		for _, a := range n.Status.Addresses {
			if a.Address != "" {
				out[a.Address] = true
			}
		}
	}
	return out
}

// service is svc with each port's selectability. A non-empty over is
// reported on every port before any other reason.
func (s snapshot) service(svc *corev1.Service, nodes map[string]bool, over Reason) Service {
	typ := string(svc.Spec.Type)
	if typ == "" {
		typ = string(corev1.ServiceTypeClusterIP)
	}
	out := Service{Namespace: svc.Namespace, Name: svc.Name, Type: typ, Selector: maps.Clone(svc.Spec.Selector), Ports: []Port{}}
	mine := s.slicesOf(svc)
	for _, sp := range svc.Spec.Ports {
		p := Port{Name: sp.Name, Port: sp.Port, Protocol: protocol(sp.Protocol)}
		targets, addrs := backends(mine, sp.Name, p.Protocol)
		if len(targets) == 1 {
			p.TargetPort = targets[0]
		}
		switch {
		case over != "":
			p.Reason = over
		case len(svc.Spec.Selector) == 0:
			p.Reason = ReasonNoSelector
		case p.Protocol != string(corev1.ProtocolTCP):
			p.Reason = ReasonNotTCP
		case len(targets) != 1:
			p.Reason = ReasonTargetPortUnresolved
		case slices.ContainsFunc(addrs, func(a string) bool { return nodes[a] }):
			p.Reason = ReasonHostNetwork
		}
		out.Ports = append(out.Ports, p)
	}
	slices.SortStableFunc(out.Ports, func(a, b Port) int {
		return cmp.Or(cmp.Compare(a.Port, b.Port), cmp.Compare(a.Protocol, b.Protocol), cmp.Compare(a.Name, b.Name))
	})
	return out
}

// sliceController is the managed-by value of the EndpointSlices the
// control plane writes for a Service with a selector.
const sliceController = "endpointslice-controller.k8s.io"

// slicesOf is svc's EndpointSlices: those in its namespace labelled with
// its name and written by the EndpointSlice controller.
func (s snapshot) slicesOf(svc *corev1.Service) []*discoveryv1.EndpointSlice {
	var out []*discoveryv1.EndpointSlice
	for _, es := range s.slices {
		// Only the controller's own slices: a hand-written one carrying
		// the service-name label would otherwise add target ports and
		// backends the Service's selector never chose.
		if es.Namespace == svc.Namespace && es.Labels[discoveryv1.LabelServiceName] == svc.Name &&
			es.Labels[discoveryv1.LabelManagedBy] == sliceController {
			out = append(out, es)
		}
	}
	return out
}

// backends is, for the Service port called name with protocol, the
// distinct numeric target ports and the addresses of the ready backends
// that serve it. A slice port matches by name (the EndpointSlice controller
// names it after the Service port) and protocol. An endpoint whose ready
// condition is unset counts as ready, as the API defines it.
func backends(eps []*discoveryv1.EndpointSlice, name, proto string) (targets []int32, addrs []string) {
	for _, es := range eps {
		var ready []discoveryv1.Endpoint
		for _, e := range es.Endpoints {
			if e.Conditions.Ready == nil || *e.Conditions.Ready {
				ready = append(ready, e)
			}
		}
		if len(ready) == 0 {
			continue
		}
		for _, p := range es.Ports {
			if p.Port == nil || deref(p.Name) != name || protocolPtr(p.Protocol) != proto {
				continue
			}
			if !slices.Contains(targets, *p.Port) {
				targets = append(targets, *p.Port)
			}
			for _, e := range ready {
				addrs = append(addrs, e.Addresses...)
			}
		}
	}
	return targets, addrs
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// protocol is p, TCP when unset (the API server's default).
func protocol(p corev1.Protocol) string {
	if p == "" {
		return string(corev1.ProtocolTCP)
	}
	return string(p)
}

func protocolPtr(p *corev1.Protocol) string {
	if p == nil {
		return string(corev1.ProtocolTCP)
	}
	return protocol(*p)
}

// NodeIPs is every InternalIP and ExternalIP of every node, sorted and
// distinct (IMM-2762): what the CIDR floor must cover, since a session that
// reaches a node address reaches every NodePort on it. Hostname and DNS
// address types are left out. ErrNotSynced until Synced.
func (d *Discovery) NodeIPs() ([]string, error) {
	if !d.Synced() {
		return nil, ErrNotSynced
	}
	s, err := d.snapshot()
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, n := range s.nodes {
		for _, a := range n.Status.Addresses {
			if (a.Type == corev1.NodeInternalIP || a.Type == corev1.NodeExternalIP) && a.Address != "" {
				set[a.Address] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(set)), nil
}
