package agentdocs

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// SessionFile is where the harness writes the rendered session file inside
// the pod. The image's root filesystem is read-only and /tmp is writable, so
// the file lives there; the harness lists SessionDir in the SDK's
// additionalDirectories so the Read tool opens it without a prompt.
const (
	SessionDir  = "/tmp/huddle-agent"
	SessionFile = SessionDir + "/session.md"
)

// SessionFacts is everything session.md says, taken by the server from the
// launch plan (the same values that build the pod), so it cannot drift from
// what the pod has. It holds names and counts, never a secret value.
type SessionFacts struct {
	Project, SessionID string
	// ProjectSlug and OrgSlug name the project's page for the "Link to
	// files" line (IMM-2779): /projects/<ProjectSlug>?tab=files&org=<OrgSlug>.
	// The line is left out when ProjectSlug is empty.
	ProjectSlug, OrgSlug string
	// Unattended: no tools and nobody to ask.
	Unattended bool
	// MCP are the servers this launch attached (HUDDLE_MCP_SERVERS).
	MCP []string
	// Personal are the attached servers that are the starter's own (names
	// start with my_); empty when the launch attached none. They are also in MCP.
	Personal []string
	// Internet: the project's internet switch (public addresses, TCP 80 and 443).
	Internet bool
	// Egress is one line per allow-list entry; CIDRs one per custom network
	// rule, taken from the launch's rules.
	Egress, CIDRs []string
	// Services are the in-cluster Services the launch's allow-list reaches
	// (IMM-2911), in namespace and name order, read from the same discovery
	// snapshot as the NetworkPolicy. Names and ports only.
	Services []ServiceFact
	// SecretNames are the project secrets delivered as env vars (names only).
	SecretNames []string
	// KubeAccess is the Kubernetes access this launch has (the ServiceAccount
	// subject), "" for none; the server takes it from the launch plan.
	KubeAccess string
	// KubeBindings are the roles bound to that ServiceAccount (and to the
	// groups every ServiceAccount, or every one in its namespace, belongs to)
	// when the launch started, read by the server from the RoleBindings and
	// ClusterRoleBindings (IMM-2963). Names only.
	KubeBindings []KubeBinding
	// KubeBindingsUnknown: the bindings could not be read at launch, so
	// KubeBindings says nothing about what the account holds.
	KubeBindingsUnknown bool
	// KubeAPIServer: the install configured the API server egress rule
	// (HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS), so the pod's NetworkPolicy
	// lets it reach the API server.
	KubeAPIServer bool
	// Integrations are the integrations this launch has: enabled for the
	// organization and, for a project-scoped kind, set up on the project
	// (IMM-3054). One line each, names and paths only, never a secret value.
	Integrations []IntegrationFact
	// IntegrationsUnreadable: the launch could not read which integrations it
	// has, so the section says so instead of listing a partial set.
	IntegrationsUnreadable bool
	// Goal is the session's active goal (IMM-3058), nil when it has none: a
	// goal that was never set, was cleared or already has an outcome is left
	// out. The section is a note for the agent; the harness enforces the goal
	// on its own.
	Goal *GoalFact
	// Repos are the paths of the linked repositories cloned into this
	// session's own /repos volume (IMM-3041), empty when the launch has none.
	// The "Isolation" section (IMM-3099) is written only when it is not.
	Repos []string
}

// GoalFact is a session's active goal as session.md says it.
type GoalFact struct {
	Objective, Criteria string
	// NoReport is true when the session's harness is known to have no
	// goal_report tool (IMM-3075): the section then says the goal and leaves out
	// the sentence about reporting with a tool the agent does not have.
	NoReport bool
}

// IntegrationFact is one integration session.md lists. Kind orders the list;
// Name is what a person sees; Line says what the agent has from it.
type IntegrationFact struct {
	Kind, Name, Line string
}

// KubeBinding is one role the project's ServiceAccount holds. Namespace is
// empty for a ClusterRoleBinding (the role applies cluster-wide). Role is
// "Role/<name>" or "ClusterRole/<name>"; Binding is the binding's name.
type KubeBinding struct {
	Namespace, Role, Binding string
}

// MaxListedKubeBindings is the most bindings session.md lists; the rest are
// counted.
const MaxListedKubeBindings = 40

// ServiceFact is one reachable Service: its namespace, name and ports.
type ServiceFact struct {
	Namespace, Name string
	Ports           []PortFact
}

// PortFact is one Service port. Name is empty for a single unnamed port;
// Protocol is TCP, UDP or SCTP.
type PortFact struct {
	Name     string
	Port     int32
	Protocol string
}

// MaxListedServices is the most Services session.md lists; the rest are
// counted in an "and N more" line. 60 Services is about 6 KiB of text, a tenth
// of the 64 KiB the hub accepts and a few thousand tokens the agent reads once,
// and it holds the largest allow-list measured so far (the homelab's 75 Service
// ports, which are fewer Services). A whole-network (cluster) row on a big cluster
// would otherwise list hundreds.
const MaxListedServices = 60

// MaxListedPorts is the most ports session.md lists for one Service; the rest
// are counted. With MaxListedServices it bounds the list: 60 Services of 8
// ports at the longest DNS names is about 40 KiB, under the hub's 64 KiB.
const MaxListedPorts = 8

// Clone is a copy of f that shares no slice with it, so a change to the
// copy cannot reach the original.
func (f SessionFacts) Clone() SessionFacts {
	s0 := f.Services
	f.MCP = append([]string(nil), f.MCP...)
	f.Personal = append([]string(nil), f.Personal...)
	f.Egress = append([]string(nil), f.Egress...)
	f.CIDRs = append([]string(nil), f.CIDRs...)
	f.SecretNames = append([]string(nil), f.SecretNames...)
	f.KubeBindings = append([]KubeBinding(nil), f.KubeBindings...)
	f.Integrations = append([]IntegrationFact(nil), f.Integrations...)
	f.Repos = append([]string(nil), f.Repos...)
	if f.Goal != nil {
		g := *f.Goal
		f.Goal = &g
	}
	f.Services = make([]ServiceFact, len(f.Services))
	copy(f.Services, s0)
	for i := range f.Services {
		f.Services[i].Ports = append([]PortFact(nil), f.Services[i].Ports...)
	}
	return f
}

// RenderSession is the text of session.md: one line per fact.
func RenderSession(f SessionFacts) string {
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	list := func(xs []string, none string) string {
		if len(xs) == 0 {
			return none
		}
		xs = append([]string(nil), xs...)
		sort.Strings(xs)
		return strings.Join(xs, ", ")
	}
	line("# This session (MCP servers update live; other facts are as of its start, and a change to them needs a Restart)")
	line("- Project: %s. Session id: %s.", f.Project, f.SessionID)
	line("- Files: /workspace is the project's shared file folder.")
	if f.ProjectSlug != "" {
		base := "/projects/" + url.PathEscape(f.ProjectSlug) + "?tab=files"
		if f.OrgSlug != "" {
			base += "&org=" + url.QueryEscape(f.OrgSlug)
		}
		line("- Link to files: %s. Add &file=<path relative to /workspace, e.g. docs/a.md, URL-encoded> to link a file, or &path=<folder relative to /workspace, URL-encoded> to link a folder.", base)
	}
	line("- Stream: your replies are shown as GitHub-flavoured Markdown (tables, task lists, fenced code with a language). An image shows inline only when it is a file in /workspace (`![chart](out/chart.png)`, a path relative to /workspace; png, jpeg, gif, webp or avif; no `..`), or a data URI under 512 KiB (`data:image/png;base64,...`). An external http(s) image URL is shown as a link and never loaded, so save the file in /workspace instead.")
	personal := "not attached"
	if len(f.Personal) > 0 {
		personal = list(f.Personal, "")
	}
	if len(f.MCP) == 0 {
		line("- MCP servers attached: none. Personal servers: %s.", personal)
	} else {
		names := make([]string, len(f.MCP))
		for i, n := range f.MCP {
			names[i] = "mcp__" + n + "__*"
		}
		line("- MCP servers attached: %s. Personal servers: %s.", list(names, ""), personal)
	}
	if f.Internet {
		line("- Internet: on (public addresses, TCP 80 and 443).")
	} else {
		line("- Internet: off.")
	}
	line("- In-cluster allow-list: %s.", list(f.Egress, "empty"))
	renderServices(&b, f.Services)
	line("- Custom network rules: %s.", list(f.CIDRs, "none"))
	renderKube(&b, f)
	line("- Secrets as env vars (names only): %s.", list(f.SecretNames, "none"))
	if f.Unattended {
		line("- Approvals: unattended, so you have no tools and nobody to ask.")
	} else {
		line("- Approvals: tools outside your set wait for a person in the chat. Participants: see the session's Participants tab.")
	}
	renderIntegrations(&b, f.Integrations, f.IntegrationsUnreadable)
	renderIsolation(&b, f.Repos)
	renderGoal(&b, f.Goal)
	return b.String()
}

// renderIsolation writes the "## Isolation" section (IMM-3099), and nothing
// when the launch has no repository workspace: the claims are about /repos, so
// they are only true, and only useful, when this session has one.
func renderIsolation(b *strings.Builder, repos []string) {
	if len(repos) == 0 {
		return
	}
	fmt.Fprintf(b, "\n## Isolation\n"+
		"- You run in your own pod. /repos is your session's own volume (%s): no other session, child or parent, can see it.\n"+
		"- Only /workspace (the project's shared file folder) and the git remote are shared between sessions.\n"+
		"- A sub-agent you dispatch has its own pod and its own /repos, so it does not see your checkout and you do not see its commits.\n"+
		"- To hand commits to another session, push a branch to origin and have the other session run `git fetch`. Never report a local path or an unpushed sha as a handoff.\n",
		strings.Join(repos, ", "))
}

// renderGoal writes the "## Goal" section (IMM-3058), and nothing when the
// session has no active goal. The goal changes while the session runs; this
// file is rewritten when it does.
func renderGoal(b *strings.Builder, g *GoalFact) {
	if g == nil {
		return
	}
	fmt.Fprintf(b, "\n## Goal\n- Objective: %s\n", g.Objective)
	if g.Criteria != "" {
		fmt.Fprintln(b, "- Criteria (done when all of these hold):")
		for _, l := range strings.Split(strings.ReplaceAll(strings.ReplaceAll(g.Criteria, "\r\n", "\n"), "\r", "\n"), "\n") {
			fmt.Fprintf(b, "  > %s\n", l)
		}
	}
	if g.NoReport {
		return
	}
	fmt.Fprintln(b, "- You cannot end your turn until you call the mcp__huddle_goal__goal_report tool: status \"met\" with evidence for each criterion, or status \"blocked\" with why you need the owner. The owner may edit or clear the goal at any time.")
}

// renderIntegrations writes the "## Integrations" section in kind order, and
// nothing when the launch has none, so a session without integrations renders
// exactly as it did before.
func renderIntegrations(b *strings.Builder, ints []IntegrationFact, unreadable bool) {
	if unreadable {
		fmt.Fprintln(b, "\n## Integrations\n- Integrations could not be read for this launch.")
		return
	}
	if len(ints) == 0 {
		return
	}
	ints = append([]IntegrationFact(nil), ints...)
	sort.SliceStable(ints, func(i, j int) bool { return ints[i].Kind < ints[j].Kind })
	fmt.Fprintln(b, "\n## Integrations")
	for _, in := range ints {
		fmt.Fprintf(b, "- %s: %s\n", in.Name, in.Line)
	}
}

// renderServices writes the reachable Services, grouped by namespace, at most
// MaxListedServices of them, then a line counting the rest. Nothing when there
// are none.
func renderServices(b *strings.Builder, svcs []ServiceFact) {
	if len(svcs) == 0 {
		return
	}
	fmt.Fprintf(b, "- In-cluster Services you can reach. Always use the full DNS name, as in name.namespace.svc.cluster.local: the short name does not resolve from another namespace. Use the port listed, not a guess:\n")
	shown := svcs
	if len(shown) > MaxListedServices {
		shown = shown[:MaxListedServices]
	}
	cur := ""
	for _, s := range shown {
		if s.Namespace != cur {
			cur = s.Namespace
			fmt.Fprintf(b, "  - namespace %s:\n", cur)
		}
		shownPorts := s.Ports
		if len(shownPorts) > MaxListedPorts {
			shownPorts = shownPorts[:MaxListedPorts]
		}
		ports := make([]string, len(shownPorts))
		for i, p := range shownPorts {
			ports[i] = fmt.Sprintf("%d/%s", p.Port, p.Protocol)
			if p.Name != "" {
				ports[i] += " (" + p.Name + ")"
			}
		}
		if more := len(s.Ports) - len(shownPorts); more > 0 {
			ports = append(ports, fmt.Sprintf("and %d more ports", more))
		}
		fmt.Fprintf(b, "    - %s.%s.svc.cluster.local: %s\n", s.Name, s.Namespace, strings.Join(ports, ", "))
	}
	if more := len(svcs) - len(shown); more > 0 {
		fmt.Fprintf(b, "  - and %d more Services the allow-list reaches, not listed here to keep this file short.\n", more)
	}
}

// renderKube is the Kubernetes lines of session.md (IMM-2963): the subject,
// how the token is used, the roles it holds, how to check and the one
// example. It names bindings and roles, never a token value.
func renderKube(b *strings.Builder, f SessionFacts) {
	if f.KubeAccess == "" {
		fmt.Fprintln(b, "- Kubernetes access: none.")
		return
	}
	fmt.Fprintf(b, "- Kubernetes access: you run in a pod as %s. Its token is mounted at %s, so kubectl and the API use it with no kubeconfig. Never print the token.\n", f.KubeAccess, KubeTokenDir)
	if ns, name, ok := splitSubject(f.KubeAccess); ok {
		fmt.Fprintf(b, "  - To be granted access, a RoleBinding subject must read exactly: kind: ServiceAccount, name: %s, namespace: %s. Access is requested with a pull request that adds that RoleBinding to the target namespace's own manifests (its GitOps source); you cannot grant it to yourself.\n", name, ns)
	}
	switch {
	case f.KubeBindingsUnknown:
		fmt.Fprintln(b, "  - Roles: could not be read at launch. Check with `kubectl auth can-i --list -n <namespace>`.")
	case len(f.KubeBindings) == 0:
		fmt.Fprintln(b, "  - Roles: none bound, so you can do only what any authenticated account can. To get more, open a pull request adding a RoleBinding for the subject above to the target namespace's manifests (see llms/kubernetes.md).")
	default:
		bs := append([]KubeBinding(nil), f.KubeBindings...)
		sort.Slice(bs, func(i, j int) bool {
			if bs[i].Namespace != bs[j].Namespace {
				return bs[i].Namespace < bs[j].Namespace
			}
			if bs[i].Role != bs[j].Role {
				return bs[i].Role < bs[j].Role
			}
			return bs[i].Binding < bs[j].Binding
		})
		fmt.Fprintln(b, "  - Roles at launch:")
		for i, k := range bs {
			if i == MaxListedKubeBindings {
				fmt.Fprintf(b, "    - and %d more bindings\n", len(bs)-MaxListedKubeBindings)
				break
			}
			where, kind := "namespace "+k.Namespace, "RoleBinding"
			if k.Namespace == "" {
				where, kind = "whole cluster", "ClusterRoleBinding"
			}
			fmt.Fprintf(b, "    - %s: %s (%s %s)\n", where, k.Role, kind, k.Binding)
		}
	}
	if f.KubeAPIServer {
		fmt.Fprintln(b, "  - The API server is allowed by your network policy.")
	} else {
		fmt.Fprintln(b, "  - This install has no API server egress rule configured, so a call to the API server may time out. Say so to an Organization Admin instead of retrying.")
	}
	fmt.Fprintln(b, "  - Try before saying you cannot: `kubectl auth can-i --list -n <namespace>`, then for example `kubectl logs -n <namespace> deploy/<name>`. kubectl is in the coding, ops and media images; if `command -v kubectl` finds nothing, Read "+Dir+"/llms/kubernetes.md, which also covers lacking access.")
}

// KubeTokenDir is where the pod mounts the ServiceAccount token, the standard
// in-cluster path (harness/runtime/kube.TokenMountPath).
const KubeTokenDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// splitSubject splits system:serviceaccount:<namespace>:<name>.
func splitSubject(sub string) (ns, name string, ok bool) {
	p := strings.Split(sub, ":")
	if len(p) != 4 || p[0] != "system" || p[1] != "serviceaccount" || p[2] == "" || p[3] == "" {
		return "", "", false
	}
	return p[2], p[3], true
}
