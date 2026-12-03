package server

import (
	"context"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Live MCP server changes (IMM-2774, epic IMM-2769).
//
// A run's MCP servers used to be fixed at launch. Now a create, enable,
// disable or delete of an MCP server, at any tier (install, organization,
// project or personal), recomputes the servers of each running session it may
// reach and gives the run the new list:
//
//   - the list is worked out by the launch's own code (launchMCPNames), so
//     the tiers and the project's overrides, a personal server only for the
//     session's starter and the allow_personal_mcp switches all apply exactly
//     as at a launch. The run keeps the mcpLaunch it was launched with (who
//     started it, whether it is unattended). Who else is in the session is not
//     read: a personal call is judged by its requester (mcprequester.go);
//   - the run's allowed set (mcpAllowed) is replaced, which is what the proxy
//     checks first (mcpCheck), and the whole list goes to the harness as
//     ToHarness.McpServers, only when its Hello advertised live_mcp_servers;
//   - a harness without that capability is sent nothing and keeps the tools
//     it launched with, so the set only ever shrinks for it: a server turned
//     off or deleted leaves the set at once, and a server added is never put
//     in it, since the harness has no tool for it. The proxy also asks the
//     registry on every call, so a disabled or deleted server is refused even
//     before the set is touched;
//   - a project change reaches the runs of that project, children included
//     (every active run of the project); an organization, install or
//     personal change reaches every running run, and a run whose list does
//     not change is still sent it, because an edit of a server (its url or
//     header) changes no name and the harness refreshes its tool list on any
//     push. A personal server is only ever in the list
//     of the run whose starter owns it, so the broad reach adds no access.

// mcpPushTimeout bounds one MCPChanged.
const mcpPushTimeout = 30 * time.Second

// mcpServersSetter is a session that can be given its MCP servers: the hub's
// Session does (IMM-2773).
type mcpServersSetter interface {
	SetMcpServers(ctx context.Context, servers []*harnessv1.McpServer) error
	LiveMcpServersSupported() bool
}

// mcpAllows reports whether name is in the run's allowed set.
func (r *sessionRun) mcpAllows(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.mcpAllowed[name]
}

// mcpAllowedNames is the run's allowed set, sorted.
func (r *sessionRun) mcpAllowedNames() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := make([]string, 0, len(r.mcpAllowed))
	for n := range r.mcpAllowed {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// mcpOwnerNow is the owner whose personal servers the run resolves.
func (r *sessionRun) mcpOwnerNow() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.mcpOwner
}

// MCPChanged tells the running sessions that an MCP server changed. A valid
// project is the project whose own server it was; the zero UUID means a server
// of an organization, the install or a person, which may reach any project.
func (a *SessionAPI) MCPChanged(ctx context.Context, project pgtype.UUID) {
	if a.runner == nil {
		return
	}
	c := a.runner
	// A client that goes away must not stop the recompute halfway.
	parent := context.WithoutCancel(ctx)
	wait := mcpPushTimeout
	if c.mcpPushWait > 0 {
		wait = c.mcpPushWait
	}
	ctx, cancel := context.WithTimeout(parent, wait)
	defer cancel()
	// One change at a time, so two close together reach a harness in order.
	c.mcpPushMu.Lock()
	defer c.mcpPushMu.Unlock()
	var runs []*sessionRun
	if project.Valid {
		runs = c.activeOfProject(uuidString(project))
	} else {
		runs = c.activeRuns()
	}
	for _, r := range runs {
		a.refreshRunMCP(ctx, r)
	}
	// A server that appeared, went or changed tier changes which inherited MCP
	// rules still hold (IMM-2907): a project's own server shadows the wider
	// tiers' rules for its tools. A session whose harness cannot be told is
	// stopped, as for a deleted rule, since a stale rule could allow the
	// shadowing server's tools unasked.
	// The rule push has a budget of its own: the refresh above may have spent
	// the first one, and a push that starts with an expired context would
	// fail every read and, as a revoke, stop sessions for nothing. MCPChanged
	// cannot tell a server that only widens from one that shadows or removes,
	// so it stays a revoke (fail closed); only the budget is fresh.
	rulesCtx, cancelRules := context.WithTimeout(parent, wait)
	defer cancelRules()
	c.pushRulesTo(rulesCtx, runs, true)
}

// activeRuns are all the runs in flight.
func (c *sessionRunner) activeRuns() []*sessionRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*sessionRun, 0, len(c.active))
	for _, r := range c.active {
		out = append(out, r)
	}
	return out
}

// mcpEntry is one server of a run's recomputed list.
type mcpEntry struct {
	name string
	tier harnessv1.McpTier
}

func wireMCPTier(tier string) harnessv1.McpTier {
	switch tier {
	case MCPTierInstall:
		return harnessv1.McpTier_MCP_TIER_INSTALL
	case MCPTierOrganization:
		return harnessv1.McpTier_MCP_TIER_ORGANIZATION
	case MCPTierProject:
		return harnessv1.McpTier_MCP_TIER_PROJECT
	case MCPTierPersonal:
		return harnessv1.McpTier_MCP_TIER_PERSONAL
	}
	return harnessv1.McpTier_MCP_TIER_UNSPECIFIED
}

// runMCPEntries is the servers r may have now, by the launch's rules. ok is
// false when they could not be worked out, in which case the run is left as it
// is (the proxy still asks the registry on every call).
func (a *SessionAPI) runMCPEntries(ctx context.Context, r *sessionRun) (entries []mcpEntry, owner string, ok bool) {
	names, _, owner, err := a.launchMCPNames(ctx, r.projectID2(), r.mcpLaunch)
	if err != nil {
		a.log.Warn("session: recompute the MCP servers failed", zap.String("session_id", r.idStr), zap.Error(err))
		return nil, "", false
	}
	lookup := withMCPOwner(ctx, owner)
	owned := false
	for _, n := range mcpNames(names) {
		if n == HuddleMailServer {
			entries = append(entries, mcpEntry{name: n})
			continue
		}
		cfg, found, err := a.runner.mcp.servers.MCPServer(lookup, r.projectID, n)
		if err != nil {
			a.log.Warn("session: read an MCP server to recompute a session's servers failed", zap.String("session_id", r.idStr), zap.String("server", n), zap.Error(err))
			return nil, "", false
		}
		if !found || !cfg.Enabled {
			continue
		}
		if cfg.Tier == MCPTierPersonal {
			owned = true
		}
		entries = append(entries, mcpEntry{name: n, tier: wireMCPTier(cfg.Tier)})
	}
	if !owned {
		owner = ""
	}
	return entries, owner, true
}

// projectID2 is the run's project as a UUID.
func (r *sessionRun) projectID2() pgtype.UUID {
	var id pgtype.UUID
	_ = id.Scan(r.projectID)
	return id
}

// refreshRunMCP recomputes one run's servers, applies them to its allowed
// set and pushes them to its harness when that takes them.
func (a *SessionAPI) refreshRunMCP(ctx context.Context, r *sessionRun) {
	if r.unattended || a.mcpServers == nil || a.runner.mcp == nil || a.runner.mcp.servers == nil {
		return
	}
	entries, owner, ok := a.runMCPEntries(ctx, r)
	if !ok {
		return
	}
	r.mu.Lock()
	sess := r.session
	r.mu.Unlock()
	setter, _ := sess.(mcpServersSetter)
	helloed := false
	select {
	case <-r.helloC:
		helloed = true
	default:
	}
	// A harness that has not said Hello yet may still be capable, and the hub
	// holds the list for it until it attaches.
	live := setter != nil && (!helloed || setter.LiveMcpServersSupported())

	next := make(map[string]bool, len(entries))
	wire := make([]*harnessv1.McpServer, 0, len(entries))
	for _, e := range entries {
		next[e.name] = true
		wire = append(wire, &harnessv1.McpServer{Name: e.name, Tier: e.tier})
	}
	r.mu.Lock()
	old := r.mcpAllowed
	if live {
		r.mcpOwner = owner
	} else {
		// Nothing is pushed, so the harness keeps what it launched with: the
		// set can lose a server but never gain one.
		for n := range next {
			if !old[n] {
				delete(next, n)
			}
		}
	}
	r.mcpAllowed = next
	r.mu.Unlock()
	// session.md says what the run can reach now (IMM-2776). It follows the
	// allowed set, which is what the proxy enforces, whether or not this
	// harness took the push; the hub sends the file only to a capable one.
	allowed := make([]string, 0, len(next))
	for n := range next {
		allowed = append(allowed, n)
	}
	if err := r.setSessionMCP(ctx, allowed); err != nil {
		r.log.Warn("session: refresh session.md after an MCP change failed", zap.Error(err))
	}
	if !live {
		return
	}
	// The set above is already updated, so a tools/list the harness makes
	// after this push resolves against the new set. Every change is pushed,
	// even one that leaves the list as it was: the harness drops its cached
	// tools/list on any push (IMM-2775), which is what makes an edit of a
	// server's url or header reach a running session.
	if err := setter.SetMcpServers(ctx, wire); err != nil {
		r.log.Warn("session: give the harness its MCP servers failed", zap.Error(err))
	}
}
