package egress

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// The allow-list side of discovery (IMM-2464, ADR 0002 3.1): checking an
// entry an Organization Admin adds, and turning a project's entries into
// the rules of one launch.

// MaxRules is the most in-cluster Service rules one launch carries (ADR
// 0002 3.1). Past it, rules are taken in namespace, Service and port order
// and the rest are reported.
const MaxRules = 64

// Two reasons beyond discovery's own, for an allow-list entry only: they
// never appear on a discovered port.
const (
	// ReasonNotFound: the namespace, the Service or the Service port does
	// not exist (any more).
	ReasonNotFound Reason = "not_found"
	// ReasonNothingSelectable: the entry exists but resolves to no
	// selectable Service port: a Service none of whose ports is selectable.
	ReasonNothingSelectable Reason = "nothing_selectable"
)

// EntryText is r in words for an allow-list entry, as a predicate of it
// ("service media/jellyfin runs on the host network ..."), covering the two
// entry-only reasons as well as discovery's.
func (r Reason) EntryText() string {
	switch r {
	case ReasonNotFound:
		return "does not exist"
	case ReasonNothingSelectable:
		return "has no selectable Service port"
	case ReasonNotTCP:
		return "is not TCP, and only TCP is supported"
	case ReasonTargetPortUnresolved:
		return "has a target port that is not resolved (no ready backend) or differs between backends"
	}
	return r.Text()
}

// Entry is one row of a project's allow-list: the whole cluster less the
// floor (Cluster, no Namespace, IMM-2761), a whole namespace (Service
// empty), every port of one Service (Port 0), or one port of one Service
// (Port, the Service's own port number).
type Entry struct {
	// Cluster is the whole-cluster entry: every namespace outside the hard
	// floor. Namespace, Service and Port are then empty.
	Cluster   bool
	Namespace string
	Service   string
	Port      int32
	// Floor marks a floor grant (IMM-2914): the global Admin granted the
	// project this namespace or Service of the floor. It is built like any
	// other namespace or Service rule, but only for a grantable floor
	// namespace (Grantable); the core is refused (ReasonCore) and a namespace
	// outside the floor is not a grant (ReasonNotFloor). Never with Cluster.
	Floor bool
}

// String is the entry as the audit and the notices name it: "namespace
// media", "service media/tv" or "service media/tv:8989".
func (e Entry) String() string {
	switch {
	case e.Cluster:
		return "whole cluster"
	case e.Service == "":
		return e.floorText() + "namespace " + e.Namespace
	case e.Port == 0:
		return e.floorText() + "service " + e.Namespace + "/" + e.Service
	}
	return fmt.Sprintf("%sservice %s/%s:%d", e.floorText(), e.Namespace, e.Service, e.Port)
}

// floorText is "floor " for a floor grant, so the audit and the notices say
// that the target is a protected one.
func (e Entry) floorText() string {
	if e.Floor {
		return "floor "
	}
	return ""
}

// Rule is one egress rule a launch carries, in one of three shapes:
//
//   - a Service rule (Whole and Cluster false): the pods Selector names in
//     Namespace, on TCP Port, the backends' own (target) port. Service and
//     ServicePort say which Service port it came from, for ordering and the
//     notices; the rule itself carries neither.
//   - a whole-namespace rule (Whole, IMM-2761): every pod in Namespace on
//     every port, no Selector and no Port.
//   - a whole-cluster rule (Cluster): every namespace except those in
//     Except, which holds every exact floor name and every live namespace
//     matching a floor prefix or hidden, sorted. No Namespace.
//
// Each costs one rule against MaxRules.
type Rule struct {
	Namespace   string
	Selector    map[string]string
	Port        int32
	Service     string
	ServicePort int32
	Whole       bool
	Cluster     bool
	Except      []string
	// Floor marks a rule that came from a floor grant (IMM-2914). It is an
	// ordinary namespace or Service rule on the wire; the flag is only so
	// the rule's reach is read from the floor and not from discovery's
	// outside-the-floor list.
	Floor bool
}

// Skipped is an entry that gave a launch no rule, and why.
type Skipped struct {
	Entry  Entry
	Reason Reason
}

// Resolution is what a project's allow-list gives one launch.
type Resolution struct {
	// Rules are the launch's rules: at most MaxRules, each distinct, in
	// namespace, Service and port order.
	Rules []Rule
	// Skipped are the entries that gave no rule, in the entries' order.
	Skipped []Skipped
	// OverCap are the rules past MaxRules, left out, in the same order.
	OverCap []Rule
	// Reach is, for each of Rules (same index), the Services that rule
	// reaches, read from the same snapshot as the rule itself (IMM-2911):
	// a namespace rule every visible Service of the namespace, a cluster rule
	// every visible Service outside its Except list, a Service rule that one
	// Service with only the rule's port. Only selectable ports are listed and
	// a Service with none is left out. A caller that drops a rule drops its
	// Reach with it (a test's fake may leave Reach shorter than Rules).
	Reach [][]Service
}

// Services are the Services the first n rules reach, each once, ports merged
// and sorted, in namespace and name order: the list session.md shows. n past
// the end of Reach counts what there is.
func (r Resolution) Services(n int) []Service {
	type key struct{ ns, name string }
	byKey := map[key]*Service{}
	for i := 0; i < n && i < len(r.Reach); i++ {
		for _, svc := range r.Reach[i] {
			k := key{svc.Namespace, svc.Name}
			have, ok := byKey[k]
			if !ok {
				c := svc
				c.Ports = nil
				have = &c
				byKey[k] = have
			}
			for _, p := range svc.Ports {
				if !slices.ContainsFunc(have.Ports, func(q Port) bool { return q.Port == p.Port && q.Protocol == p.Protocol }) {
					have.Ports = append(have.Ports, p)
				}
			}
		}
	}
	out := make([]Service, 0, len(byKey))
	for _, svc := range byKey {
		slices.SortFunc(svc.Ports, func(a, b Port) int { return cmp.Or(cmp.Compare(a.Port, b.Port), cmp.Compare(a.Protocol, b.Protocol)) })
		out = append(out, *svc)
	}
	slices.SortFunc(out, func(a, b Service) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	return out
}

// Check reports why e may not be put on an allow-list, or "" when it may:
// ReasonFloor, ReasonHidden, ReasonNotFound, a port's own reason, or
// ReasonNothingSelectable for a Service with no selectable port. A namespace
// entry needs only a visible namespace outside the floor, and the cluster
// entry nothing (IMM-2761). ErrNotSynced until Synced.
func (d *Discovery) Check(e Entry) (Reason, error) {
	if why := FloorWhy(e); why != "" {
		return why, nil
	}
	if !d.Synced() {
		return "", ErrNotSynced
	}
	s, err := d.snapshot()
	if err != nil {
		return "", err
	}
	return s.check(e), nil
}

// Resolve turns a project's allow-list into one launch's rules (ADR 0002
// 3.1, amended by IMM-2761), from one reading of the cache: a namespace entry
// gives one rule for the whole namespace, the cluster entry one rule for
// every namespace outside the floor (its Except list read from the cache at
// this launch), a Service entry one rule per selectable port (or its one
// port). A Service rule inside a namespace or cluster rule's reach is
// dropped, since it adds nothing. An entry whose target has vanished,
// become unselectable or hidden, or is in the floor gives none and is
// reported in Skipped. ErrNotSynced until Synced.
func (d *Discovery) Resolve(entries []Entry) (Resolution, error) {
	if !d.Synced() {
		return Resolution{}, ErrNotSynced
	}
	s, err := d.snapshot()
	if err != nil {
		return Resolution{}, err
	}
	return s.resolve(entries), nil
}

// FloorWhy is why e's namespace is refused on the floor's account alone, or
// "": an ordinary entry may not name a floor namespace (ReasonFloor), and a
// floor grant must name a grantable one (ReasonCore, ReasonNotFloor). It
// needs no cluster read. A cluster entry names no namespace.
func FloorWhy(e Entry) Reason {
	switch {
	case e.Cluster:
		return ""
	case e.Floor && InCore(e.Namespace):
		return ReasonCore
	case e.Floor && !InFloor(e.Namespace):
		return ReasonNotFloor
	case !e.Floor && InFloor(e.Namespace):
		return ReasonFloor
	}
	return ""
}

// namespace is the namespace called name, or nil.
func (s snapshot) namespace(name string) *corev1.Namespace {
	for _, n := range s.ns {
		if n.Name == name {
			return n
		}
	}
	return nil
}

// check is Check over s.
func (s snapshot) check(e Entry) Reason {
	_, why := s.rulesOf(e)
	return why
}

// rulesOf is e's rules, or none and why. A port that is not selectable is
// left out of a Service entry for every port silently, since a Service's
// UDP port is not a fault of the entry; the entry is reported only when
// nothing of it is selectable. A namespace or cluster entry is one rule.
func (s snapshot) rulesOf(e Entry) ([]Rule, Reason) {
	if e.Cluster {
		return []Rule{{Cluster: true, Except: s.clusterExcept()}}, ""
	}
	if why := FloorWhy(e); why != "" {
		return nil, why
	}
	ns := s.namespace(e.Namespace)
	if ns == nil {
		return nil, ReasonNotFound
	}
	if hidden(ns.Labels) {
		return nil, ReasonHidden
	}
	if e.Service == "" {
		// One rule for the whole namespace, whatever it holds, and it
		// reaches pods no Service fronts, on any port (IMM-2761).
		return []Rule{{Namespace: e.Namespace, Whole: true, Floor: e.Floor}}, ""
	}
	svc, found := s.lookupAs(e.Namespace, e.Service, e.Floor)
	if !found {
		return nil, ReasonNotFound
	}
	if e.Port != 0 {
		var first Reason
		seen := false
		for _, p := range svc.Ports {
			if p.Port != e.Port {
				continue
			}
			if p.Selectable() {
				return selectable(svc, e.Port, e.Floor), ""
			}
			if !seen {
				first, seen = p.Reason, true
			}
		}
		if !seen {
			return nil, ReasonNotFound
		}
		return nil, first
	}
	out := selectable(svc, 0, e.Floor)
	if len(out) > 0 {
		return out, ""
	}
	if len(svc.Ports) > 0 {
		// A hidden Service reports it on every port; otherwise the first
		// port's reason says why nothing is selectable.
		return nil, svc.Ports[0].Reason
	}
	return nil, ReasonNothingSelectable
}

// clusterExcept is the whole-cluster rule's NotIn list: every exact floor
// name, then every live namespace that matches a floor prefix, is hidden, or
// is itself already in the floor, from this reading of the cache, sorted
// and distinct. A floor-prefixed namespace made after the reading is not in
// it (docs/egress.md). Never empty: the exact floor names are always there.
func (s snapshot) clusterExcept() []string {
	set := map[string]bool{}
	for _, n := range floor {
		set[n] = true
	}
	for _, n := range s.ns {
		if InFloor(n.Name) || hidden(n.Labels) {
			set[n.Name] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// selectable is svc's rules: one per selectable port, or only those with
// Service port only when it is not 0. floor marks them as a floor grant's.
func selectable(svc Service, only int32, floor bool) []Rule {
	var out []Rule
	for _, p := range svc.Ports {
		if !p.Selectable() || (only != 0 && p.Port != only) {
			continue
		}
		// svc.Selector is already discovery's copy (service), never the
		// cache's map.
		out = append(out, Rule{Namespace: svc.Namespace, Selector: svc.Selector, Port: p.TargetPort,
			Service: svc.Name, ServicePort: p.Port, Floor: floor})
	}
	return out
}

// resolve is Resolve over s.
func (s snapshot) resolve(entries []Entry) Resolution {
	var res Resolution
	var all []Rule
	for _, e := range entries {
		rules, why := s.rulesOf(e)
		if why == "" && len(rules) == 0 {
			why = ReasonNothingSelectable
		}
		if why != "" {
			res.Skipped = append(res.Skipped, Skipped{Entry: e, Reason: why})
			continue
		}
		all = append(all, rules...)
	}
	all = dropCovered(all)
	slices.SortStableFunc(all, func(a, b Rule) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Service, b.Service),
			cmp.Compare(a.ServicePort, b.ServicePort))
	})
	seen := map[string]bool{}
	var nsCache []Namespace
	for _, r := range all {
		k := r.key()
		if seen[k] {
			continue
		}
		seen[k] = true
		if len(res.Rules) < MaxRules {
			res.Rules = append(res.Rules, r)
			res.Reach = append(res.Reach, s.reach(r, &nsCache))
		} else {
			res.OverCap = append(res.OverCap, r)
		}
	}
	return res
}

// reach is the Services rule r reaches (Resolution.Reach). cache holds
// s.namespaces() once a rule needs it.
func (s snapshot) reach(r Rule, cache *[]Namespace) []Service {
	if r.Cluster || (r.Whole && !r.Floor) {
		if *cache == nil {
			*cache = s.namespaces()
		}
	}
	var out []Service
	switch {
	case r.Cluster:
		except := map[string]bool{}
		for _, n := range r.Except {
			except[n] = true
		}
		for _, ns := range *cache {
			if !except[ns.Name] {
				out = append(out, selectableServices(ns.Services)...)
			}
		}
	case r.Whole && r.Floor:
		// A granted floor namespace is not in discovery's list, which leaves
		// the floor out; read it from the floor's own.
		for _, ns := range s.floorNamespaces() {
			if ns.Name == r.Namespace {
				out = selectableServices(ns.Services)
			}
		}
	case r.Whole:
		for _, ns := range *cache {
			if ns.Name == r.Namespace {
				out = selectableServices(ns.Services)
			}
		}
	default:
		if svc, ok := s.lookupAs(r.Namespace, r.Service, r.Floor); ok {
			svc.Ports = slices.DeleteFunc(slices.Clone(svc.Ports), func(p Port) bool { return p.Port != r.ServicePort })
			out = selectableServices([]Service{svc})
		}
	}
	return out
}

// selectableServices is svcs with only their selectable ports, and without
// a Service left with none.
func selectableServices(svcs []Service) []Service {
	var out []Service
	for _, svc := range svcs {
		var ports []Port
		for _, p := range svc.Ports {
			if p.Selectable() {
				ports = append(ports, p)
			}
		}
		if len(ports) == 0 {
			continue
		}
		svc.Ports = ports
		out = append(out, svc)
	}
	return out
}

// dropCovered leaves out the rules another rule of rs already allows: any
// namespace or Service rule when a cluster rule is present (the cluster
// rule reaches every namespace outside its Except list; a rule inside the
// Except list is kept, since a hidden namespace never gets a rule and a
// floor one is refused earlier), and a Service rule in a namespace that has
// a whole-namespace rule.
func dropCovered(rs []Rule) []Rule {
	var except map[string]bool
	whole := map[string]bool{}
	for _, r := range rs {
		switch {
		case r.Cluster:
			except = map[string]bool{}
			for _, n := range r.Except {
				except[n] = true
			}
		case r.Whole:
			whole[r.Namespace] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(rs), func(r Rule) bool {
		if r.Cluster {
			return false
		}
		if except != nil && !except[r.Namespace] {
			return true
		}
		return !r.Whole && whole[r.Namespace]
	})
}

// key is what makes two rules the same NetworkPolicy rule: namespace,
// selector and port. Two Services with one selector and target port give
// one rule.
func (r Rule) key() string {
	var b strings.Builder
	switch {
	case r.Cluster:
		return "cluster"
	case r.Whole:
		return "whole\x00" + r.Namespace
	}
	b.WriteString(r.Namespace)
	for _, k := range slices.Sorted(maps.Keys(r.Selector)) {
		fmt.Fprintf(&b, "\x00%s=%s", k, r.Selector[k])
	}
	fmt.Fprintf(&b, "\x00%d", r.Port)
	return b.String()
}
