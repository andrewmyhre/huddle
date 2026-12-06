package server

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/andrewmyhre/huddle/agentdocs"
	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// SessionContextEnv is the env var a launch carries the rendered session.md in
// (IMM-2766); the harness writes it to agentdocs.SessionFile. The HUDDLE_
// prefix is reserved, so a project secret cannot set it. Names only: it never
// carries a secret value.
const SessionContextEnv = "HUDDLE_SESSION_CONTEXT"

// sessionFacts is what session.md says about one launch, read from the same
// plan values that build the pod: the MCP names the launch lists, the secret
// names it delivers, the egress rules and internet switch it applies. launchMCP
// and secretNames are the exact values launchSession puts in the env.
func sessionFacts(p labPlan, id string, unattended bool, launchMCP, secretNames []string) agentdocs.SessionFacts {
	f := agentdocs.SessionFacts{
		Project: p.projectName, SessionID: id, Unattended: unattended,
		ProjectSlug: p.projectSlug, OrgSlug: p.orgSlug,
		MCP: launchMCP, Internet: p.internetEgress, SecretNames: secretNames,
		KubeAccess: p.kubeAccess, KubeBindings: p.kubeBindings,
		KubeBindingsUnknown: p.kubeBindingsUnknown, KubeAPIServer: p.kubeAPIServer,
	}
	f.Personal = personalMCP(p.mcpOwner, launchMCP)
	f.Egress, f.CIDRs = egressFacts(p.serviceEgress)
	f.Services = p.egressServices
	f.Integrations = integrationInputsOf(p).facts(launchMCP)
	f.IntegrationsUnreadable = p.integrationsUnreadable
	for _, c := range p.github.clones {
		f.Repos = append(f.Repos, c.Path)
	}
	return f
}

// personalMCP is the attached servers that are the owner's own: none when the
// run has no owner (IMM-2747).
func personalMCP(owner string, names []string) []string {
	if owner == "" {
		return nil
	}
	var out []string
	for _, n := range names {
		if strings.HasPrefix(n, "my_") {
			out = append(out, n)
		}
	}
	return out
}

// egressFacts splits a run's service rules into allow-list lines and custom
// network rule lines.
func egressFacts(rules []runtime.ServiceEndpoint) (egress, cidrs []string) {
	for _, r := range rules {
		if r.CIDR != "" {
			cidrs = append(cidrs, describeCIDR(r))
			continue
		}
		egress = append(egress, describeEndpoint(r))
	}
	return egress, cidrs
}

// sessionContextSetter is a LabSession that takes a re-rendered session.md:
// the hub's Session (IMM-2776).
type sessionContextSetter interface {
	SetSessionContext(ctx context.Context, markdown string) error
}

// refreshSessionContext is the one hook every live change to a fact in
// session.md goes through (IMM-2776): it applies change to the run's stored
// launch facts, re-renders the file and, when the text differs from what the
// harness was last given, sends it. A harness without the live_session_context
// capability is sent nothing by the hub, and a run with no session yet keeps
// the facts for the harness's first Attached. A render the hub refuses (over
// its byte budget) is dropped whole: the facts and the file stay as they were.
// Any other send error keeps the facts (the change happened), so a later one
// renders on top of it and sends the whole text again.
func (r *sessionRun) refreshSessionContext(ctx context.Context, change func(*agentdocs.SessionFacts)) error {
	r.factsMu.Lock()
	defer r.factsMu.Unlock()
	next := r.facts.Clone()
	if change != nil {
		change(&next)
	}
	doc := agentdocs.RenderSession(next)
	if doc == r.factsDoc {
		r.facts = next
		return nil
	}
	r.mu.Lock()
	sess := r.session
	r.mu.Unlock()
	if sess == nil {
		// Not launched yet: the facts are kept, the text is not marked sent,
		// and the launch's catch-up call (change nil) sends it.
		r.facts = next
		return nil
	}
	if s, ok := sess.(sessionContextSetter); ok {
		if err := s.SetSessionContext(ctx, doc); err != nil {
			if !errors.Is(err, hub.ErrSessionContextTooLarge) {
				// The change is a fact whatever the stream did: keep it, so a
				// later change renders on top of it. factsDoc stays, so the
				// next refresh sends the text again.
				r.facts = next
			}
			return err
		}
	}
	r.facts, r.factsDoc = next, doc
	return nil
}

// setSessionMCP is the hook for a change to the run's MCP servers: the
// names the harness now has (the push from IMM-2774 calls it with the list it
// sends in McpServers).
func (r *sessionRun) setSessionMCP(ctx context.Context, names []string) error {
	return r.refreshSessionContext(ctx, func(f *agentdocs.SessionFacts) {
		f.MCP = append([]string(nil), names...)
		f.Personal = personalMCP(r.mcpOwnerNow(), names)
		// The GitHub line says whether its tools are attached (IMM-3054).
		f.Integrations = r.integ.facts(names)
	})
}

// setSessionNetwork is the hook for a change to the run's network rules and
// internet switch (IMM-2771).
func (r *sessionRun) setSessionNetwork(ctx context.Context, rules []runtime.ServiceEndpoint, services []agentdocs.ServiceFact, internet bool) error {
	return r.refreshSessionContext(ctx, func(f *agentdocs.SessionFacts) {
		f.Egress, f.CIDRs = egressFacts(rules)
		f.Services = services
		f.Internet = internet
	})
}

// describeEndpoint is one allow-list entry in a line.
func describeEndpoint(r runtime.ServiceEndpoint) string {
	switch {
	case r.Cluster:
		return fmt.Sprintf("whole cluster except %d protected namespaces", len(r.Except))
	case r.Whole:
		return "namespace " + r.Namespace + " (all ports)"
	}
	keys := make([]string, 0, len(r.Selector))
	for k := range r.Selector {
		keys = append(keys, k+"="+r.Selector[k])
	}
	sort.Strings(keys)
	return fmt.Sprintf("service %s in namespace %s port %d", strings.Join(keys, ","), r.Namespace, r.Port)
}

// describeCIDR is one custom network rule in a line: the range, the
// protocol and the ports ("any" when none is named).
func describeCIDR(r runtime.ServiceEndpoint) string {
	proto := r.Protocol
	if proto == "" {
		proto = "any protocol"
	}
	ports := "all ports"
	if len(r.Ports) > 0 {
		ps := make([]string, len(r.Ports))
		for i, p := range r.Ports {
			ps[i] = fmt.Sprint(p)
		}
		ports = "port " + strings.Join(ps, ",")
	}
	return fmt.Sprintf("%s %s %s", r.CIDR, proto, ports)
}
