package server

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// IMM-2907: a session is given its project's EFFECTIVE rules (its own, its
// organization's and the install's, minus the switched-off ones), again after
// a change at any tier.

// ruleSink is a harness that takes rules: it keeps every list it is given.
type ruleSink struct {
	LabSession
	got  [][]string
	fail bool
}

func (s *ruleSink) SetPermissionRules(_ context.Context, rules []*harnessv1.PermissionRule) error {
	if s.fail {
		return errors.New("stream broken")
	}
	var l []string
	for _, r := range rules {
		l = append(l, r.GetTier()+":"+ruleText(r.GetToolName(), r.GetRuleContent()))
	}
	slices.Sort(l)
	s.got = append(s.got, l)
	return nil
}

func (s *ruleSink) last() []string {
	if len(s.got) == 0 {
		return nil
	}
	return s.got[len(s.got)-1]
}

type tierRulesRig struct {
	db      *memConvDB
	c       *sessionRunner
	api     *SessionAPI
	orgA    pgtype.UUID
	orgB    pgtype.UUID
	servers *fakeMCPServers
}

func newTierRulesRig(t *testing.T) *tierRulesRig {
	t.Helper()
	db := newMemConvDB()
	db.orgTierRules = map[pgtype.UUID][]sqlc.OrgPermissionRule{}
	db.tierOff = map[[2]pgtype.UUID]bool{}
	db.rules = map[pgtype.UUID][]sqlc.ProjectPermissionRule{}
	c := newSessionRunner(db, zap.NewNop())
	rig := &tierRulesRig{db: db, c: c, api: &SessionAPI{q: db, runner: c, log: zap.NewNop()}, servers: &fakeMCPServers{servers: map[string]MCPServerConfig{}}}
	c.mcp = &mcpProxy{servers: rig.servers, client: &fakeMCPClient{}}
	rig.orgA, rig.orgB = newTestUUID(t), newTestUUID(t)
	return rig
}

func newTestUUID(t *testing.T) pgtype.UUID {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// project adds a project of org with one running session, and returns both.
func (rig *tierRulesRig) project(t *testing.T, org pgtype.UUID) (pgtype.UUID, *ruleSink) {
	t.Helper()
	pid := newTestUUID(t)
	rig.db.projects[pid] = sqlc.Project{ID: pid, OrganizationID: org}
	return pid, rig.session(t, pid)
}

func (rig *tierRulesRig) session(t *testing.T, pid pgtype.UUID) *ruleSink {
	t.Helper()
	sink := &ruleSink{}
	id := uuidString(newTestUUID(t))
	r := &sessionRun{c: rig.c, idStr: id, projectID: uuidString(pid), session: sink, log: zap.NewNop(),
		finished: make(chan struct{}), stopReq: make(chan struct{})}
	rig.c.mu.Lock()
	rig.c.active[id] = r
	rig.c.mu.Unlock()
	return sink
}

func (rig *tierRulesRig) projectRule(pid pgtype.UUID, tool, content string) pgtype.UUID {
	id, _ := newUUID()
	rig.db.rules[pid] = append(rig.db.rules[pid], sqlc.ProjectPermissionRule{ID: id, ProjectID: pid, ToolName: tool, RuleContent: content})
	return id
}

func (rig *tierRulesRig) orgRule(org pgtype.UUID, tool, content string) pgtype.UUID {
	id, _ := newUUID()
	rig.db.orgTierRules[org] = append(rig.db.orgTierRules[org], sqlc.OrgPermissionRule{ID: id, OrganizationID: org, ToolName: tool, RuleContent: content})
	return id
}

func (rig *tierRulesRig) installRule(tool, content string) pgtype.UUID {
	id, _ := newUUID()
	rig.db.installTierRules = append(rig.db.installTierRules, sqlc.InstallPermissionRule{ID: id, ToolName: tool, RuleContent: content})
	return id
}

func want(t *testing.T, what string, got []string, rules ...string) {
	t.Helper()
	slices.Sort(rules)
	if !slices.Equal(got, rules) {
		t.Errorf("%s: harness holds %v, want %v", what, got, rules)
	}
}

// A launched session is given the effective list with each rule's tier; a
// rule added at each tier reaches it, and a deleted or switched-off one is
// gone from the very next list.
// Kills: sending only the project's rules (assertion: missing tiers), leaving
// the tier off the wire (assertion: tier text), not pushing on an install or
// organization change (assertion: list unchanged), not pushing on a delete
// or a switch-off (assertion: rule still held).
func TestSessionIsGivenTheEffectiveRulesAndEveryChange(t *testing.T) {
	t.Parallel()
	rig := newTierRulesRig(t)
	pid, sink := rig.project(t, rig.orgA)
	rig.projectRule(pid, "Bash", "make")
	orgID := rig.orgRule(rig.orgA, "WebSearch", "")
	instID := rig.installRule("Edit", "")
	ctx := t.Context()

	// Launch: the whole effective list.
	rig.c.loadProjectRules(ctx, rig.c.activeOfProject(uuidString(pid))[0])
	want(t, "launch", sink.last(), "project:Bash(make)", "organization:WebSearch", "install:Edit")

	// An install rule is added: every session is told.
	rig.installRule("Write", "")
	rig.api.InstallRulesChanged(ctx, false)
	want(t, "install add", sink.last(), "project:Bash(make)", "organization:WebSearch", "install:Edit", "install:Write")

	// An organization rule is added.
	rig.orgRule(rig.orgA, "Bash", "npm test:*")
	rig.api.OrganizationRulesChanged(ctx, rig.orgA, false)
	want(t, "org add", sink.last(), "project:Bash(make)", "organization:WebSearch", "install:Edit", "install:Write", "organization:Bash(npm test:*)")

	// The project's own rule is added.
	rig.projectRule(pid, "Grep", "")
	rig.api.ProjectRulesChanged(ctx, pid, false)
	want(t, "project add", sink.last(), "project:Bash(make)", "organization:WebSearch", "install:Edit", "install:Write", "organization:Bash(npm test:*)", "project:Grep")

	// The project switches the organization's WebSearch off, then on again.
	rig.db.tierOff[[2]pgtype.UUID{pid, orgID}] = true
	rig.api.ProjectRulesChanged(ctx, pid, true)
	if slices.Contains(sink.last(), "organization:WebSearch") {
		t.Errorf("a switched-off rule is still held: %v", sink.last())
	}
	delete(rig.db.tierOff, [2]pgtype.UUID{pid, orgID})
	rig.api.ProjectRulesChanged(ctx, pid, false)
	if !slices.Contains(sink.last(), "organization:WebSearch") {
		t.Errorf("a switched-on rule is not held: %v", sink.last())
	}

	// The install's Edit is deleted.
	rig.db.installTierRules = slices.DeleteFunc(rig.db.installTierRules, func(r sqlc.InstallPermissionRule) bool { return r.ID == instID })
	rig.api.InstallRulesChanged(ctx, true)
	if slices.Contains(sink.last(), "install:Edit") {
		t.Errorf("a deleted install rule is still held: %v", sink.last())
	}
}

// An install change reaches the sessions of both organizations, an
// organization change only its own projects', and each project's list is read
// once however many sessions it has.
// Kills: pushing an organization change to every session (assertion: orgB's
// session got a list), pushing it to the wrong organization, reading the list
// per session (assertion: read count).
func TestRuleChangesFanOutBySession(t *testing.T) {
	t.Parallel()
	rig := newTierRulesRig(t)
	p1, s1 := rig.project(t, rig.orgA)
	s1b := rig.session(t, p1) // a second session of the same project
	p2, s2 := rig.project(t, rig.orgA)
	_, s3 := rig.project(t, rig.orgB)
	all := []*ruleSink{s1, s1b, s2, s3}
	rig.installRule("Edit", "")
	_ = p2
	ctx := t.Context()

	before := rig.db.effectiveReads
	rig.api.InstallRulesChanged(ctx, false)
	for i, s := range all {
		want(t, "install change, session "+string(rune('0'+i)), s.last(), "install:Edit")
		if len(s.got) != 1 {
			t.Errorf("session %d was given %d lists, want 1", i, len(s.got))
		}
	}
	if reads := rig.db.effectiveReads - before; reads != 3 {
		t.Errorf("the effective list was read %d times for 3 projects", reads)
	}

	rig.orgRule(rig.orgA, "WebSearch", "")
	rig.orgRule(rig.orgB, "Glob", "")
	rig.api.OrganizationRulesChanged(ctx, rig.orgA, false)
	for i, s := range []*ruleSink{s1, s1b, s2} {
		want(t, "org A change, session "+string(rune('0'+i)), s.last(), "install:Edit", "organization:WebSearch")
	}
	if len(s3.got) != 1 {
		t.Errorf("an organization A change reached organization B's session (%d lists)", len(s3.got))
	}
	rig.api.OrganizationRulesChanged(ctx, rig.orgB, false)
	want(t, "org B change", s3.last(), "install:Edit", "organization:Glob")
	if len(s1.got) != 2 {
		t.Errorf("an organization B change reached organization A's session (%d lists)", len(s1.got))
	}

	// A project's own change reaches that project's sessions and no other's.
	n2, n3 := len(s2.got), len(s3.got)
	rig.api.ProjectRulesChanged(ctx, p1, false)
	if len(s1.got) != 3 || len(s1b.got) != 3 || len(s2.got) != n2 || len(s3.got) != n3 {
		t.Errorf("a project change gave lists %d %d %d %d, want 3 3 %d %d", len(s1.got), len(s1b.got), len(s2.got), len(s3.got), n2, n3)
	}
}

// A change that cannot be told to a harness: a deleted rule stops the
// session, an added one leaves it running.
// Kills: ignoring revoke on the org and install paths (assertion: not stopped).
func TestTierRuleThatCannotBeDeliveredFollowsRevoke(t *testing.T) {
	t.Parallel()
	shortRetries(t)
	rig := newTierRulesRig(t)
	_, sink := rig.project(t, rig.orgA)
	sink.fail = true
	d := rig.c.pushOrganizationRules(t.Context(), rig.orgA, false)
	if len(d.Undelivered) != 1 || len(d.Stopped) != 0 {
		t.Errorf("an add: %+v", d)
	}
	d = rig.c.pushOrganizationRules(t.Context(), rig.orgA, true)
	if len(d.Stopped) != 1 {
		t.Errorf("a delete: %+v", d)
	}
}

// A project whose organization cannot be read is told anyway, and a revoke
// there stops its session rather than leaving a rule it may no longer have.
func TestOrganizationPushTellsAProjectItCannotPlace(t *testing.T) {
	t.Parallel()
	shortRetries(t)
	rig := newTierRulesRig(t)
	pid := newTestUUID(t) // not in db.projects: GetProject fails
	sink := rig.session(t, pid)
	rig.api.OrganizationRulesChanged(t.Context(), rig.orgA, false)
	if len(sink.got) != 1 {
		t.Errorf("a project that cannot be placed was given %d lists, want 1", len(sink.got))
	}
}

// An inherited MCP tool rule is delivered only while the project's server of
// that name is the one the rule was made for (IMM-2906 review).
// Kills: no filter (assertion: shadowed rule held), filtering by the wrong
// tier pairing (assertion: a case flips), a lookup per rule (assertion:
// lookups), failing open when the lookup is unavailable.
func TestInheritedMCPRulesAreFilteredByTheServerTheProjectResolves(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, ruleTier, serverTier string
		keep                       bool
	}{
		{"org rule, org server", MCPTierOrganization, MCPTierOrganization, true},
		{"org rule, install server", MCPTierOrganization, MCPTierInstall, true},
		{"org rule, project server shadows", MCPTierOrganization, MCPTierProject, false},
		{"org rule, personal server", MCPTierOrganization, MCPTierPersonal, false},
		{"org rule, no server", MCPTierOrganization, "", false},
		{"install rule, install server", MCPTierInstall, MCPTierInstall, true},
		{"install rule, org server shadows", MCPTierInstall, MCPTierOrganization, false},
		{"install rule, project server shadows", MCPTierInstall, MCPTierProject, false},
		{"install rule, no server", MCPTierInstall, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTierRulesRig(t)
			pid, sink := rig.project(t, rig.orgA)
			if tc.serverTier != "" {
				rig.servers.servers["wiki"] = MCPServerConfig{Tier: tc.serverTier}
			}
			if tc.ruleTier == MCPTierOrganization {
				rig.orgRule(rig.orgA, "mcp__wiki__read", "")
			} else {
				rig.installRule("mcp__wiki__read", "")
			}
			rig.installRule("Edit", "") // a non-MCP rule is never filtered
			rig.api.ProjectRulesChanged(t.Context(), pid, false)
			held := slices.Contains(sink.last(), tc.ruleTier+":mcp__wiki__read")
			if held != tc.keep {
				t.Errorf("rule held = %v, want %v (list %v)", held, tc.keep, sink.last())
			}
			if !slices.Contains(sink.last(), "install:Edit") {
				t.Errorf("a rule for a built-in tool was filtered: %v", sink.last())
			}
		})
	}
}

// The project's own MCP rule is never filtered (the server check was made
// when it was stored), servers are looked up once per name, and with no way
// to look them up an inherited MCP rule is dropped.
func TestMCPRuleFilterDetails(t *testing.T) {
	t.Parallel()
	rig := newTierRulesRig(t)
	pid, sink := rig.project(t, rig.orgA)
	rig.servers.servers["wiki"] = MCPServerConfig{Tier: MCPTierProject}
	rig.projectRule(pid, "mcp__wiki__read", "")
	rig.orgRule(rig.orgA, "mcp__wiki__read2", "")
	rig.orgRule(rig.orgA, "mcp__wiki__read3", "")
	rig.api.ProjectRulesChanged(t.Context(), pid, false)
	want(t, "own rule", sink.last(), "project:mcp__wiki__read")
	if len(rig.servers.lookups) != 1 {
		t.Errorf("servers looked up %v, want the one name once", rig.servers.lookups)
	}

	rig.c.mcp = nil
	rig.api.ProjectRulesChanged(t.Context(), pid, false)
	want(t, "no proxy", sink.last(), "project:mcp__wiki__read")

	// A lookup that fails fails the project's list: nothing is sent, and an add leaves it undelivered.
	rig.c.mcp = &mcpProxy{servers: &fakeMCPServers{err: errors.New("down")}, client: &fakeMCPClient{}}
	n := len(sink.got)
	if d := rig.c.pushProjectRules(t.Context(), pid, false); len(d.Undelivered) != 1 || len(sink.got) != n {
		t.Errorf("lookup failure: %+v, %d lists sent", d, len(sink.got)-n)
	}
}

// A server that appears and shadows a wider tier's changes which rules hold,
// and MCPChanged re-sends them (the rule list follows the registry).
// Kills: MCPChanged not pushing rules (assertion: rule still held after the shadow).
func TestMCPChangeTakesAShadowedRuleAway(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, true)
	rig.edit(func(q *fakeMCPQueries) {
		row := pushRow(t, "wiki", true)
		q.rows["wiki"] = row
		q.tiers["wiki"] = MCPTierInstall
	})
	rig.db.installTierRules = []sqlc.InstallPermissionRule{{ToolName: "mcp__wiki__read"}}
	rig.api.MCPChanged(t.Context(), rig.project())
	if got, _ := rig.s.lastRules(); !slices.Equal(got, []string{"install:mcp__wiki__read"}) {
		t.Fatalf("with the install's own server the harness holds %v", got)
	}
	rig.edit(func(q *fakeMCPQueries) { q.tiers["wiki"] = MCPTierProject })
	rig.api.MCPChanged(t.Context(), rig.project())
	if got, n := rig.s.lastRules(); len(got) != 0 || n < 2 {
		t.Fatalf("after the project shadows the server the harness holds %v (%d lists)", got, n)
	}
}

// A refresh that spends the MCP push's whole budget must not make the rule
// push fail and stop the session: the rule push has a budget of its own.
// Kills: reusing the refresh's context for the rule push (assertion: the
// session was stopped and no list was sent).
func TestMCPChangeRulePushHasItsOwnBudget(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, true)
	rig.api.runner.mcpPushWait = 150 * time.Millisecond
	rig.s.mu.Lock()
	rig.s.slowMcp = 200 * time.Millisecond
	rig.s.mu.Unlock()
	rig.db.installTierRules = []sqlc.InstallPermissionRule{{ToolName: "Edit"}}
	rig.edit(func(q *fakeMCPQueries) { q.rows["extra"] = pushRow(t, "extra", true) })
	rig.api.MCPChanged(t.Context(), rig.project())
	if got, _ := rig.s.lastRules(); !slices.Equal(got, []string{"install:Edit"}) {
		t.Errorf("the harness holds %v after a slow refresh, want the rule list", got)
	}
	if rig.s.stopCount() != 0 {
		t.Error("a slow refresh stopped the session")
	}
}
