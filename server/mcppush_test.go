package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// IMM-2774: a change of an MCP server reaches the running sessions. The
// registry is fakeMCPQueries behind a real MCPStore, so the tiers, the
// overrides and the personal rows resolve exactly as at a launch.

type pushRig struct {
	*partRig
	q  *fakeMCPQueries
	id string
	r  *sessionRun
	s  *fakeLabSession
}

func pushRow(t *testing.T, name string, enabled bool) sqlc.ProjectMcpServer {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	return sqlc.ProjectMcpServer{ID: id, Name: name, Url: "https://" + name + ".example/mcp", Transport: "http", AuthKind: "none", Enabled: enabled}
}

// newPushRig starts alice's session with the project's "docs" server and,
// when capable, a harness whose Hello advertised live_mcp_servers.
func newPushRig(t *testing.T, capable bool) *pushRig {
	t.Helper()
	rig := newPartRig(t)
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch))
	q := &fakeMCPQueries{rows: map[string]sqlc.ProjectMcpServer{"docs": pushRow(t, "docs", true)}, tiers: map[string]string{}, off: map[string]bool{},
		personal: map[string][]sqlc.ProjectMcpServer{}, users: map[string]sqlc.User{alice: {Subject: alice, Name: "Alice"}}}
	store := NewMCPStore(q, nil, nil)
	rig.api.WithMCPServers(store.EnabledNames)
	rig.api.WithPersonalMCPServers(store.PersonalLaunch)
	rig.api.runner.mcp = &mcpProxy{servers: store, client: &fakeMCPClient{}}
	id := rig.started(t)
	r := rig.api.runner.activeSession(id)
	if r == nil {
		t.Fatal("no run")
	}
	waitUntil(t, "hello", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.helloed })
	s := r.session.(*fakeLabSession)
	s.mu.Lock()
	s.mcpCapable = capable
	s.mu.Unlock()
	return &pushRig{partRig: rig, q: q, id: id, r: r, s: s}
}

func (rig *pushRig) project() pgtype.UUID {
	var id pgtype.UUID
	if err := id.Scan(rig.partRig.project); err != nil {
		panic(err)
	}
	return id
}

func (rig *pushRig) edit(fn func(q *fakeMCPQueries)) {
	rig.q.mu.Lock()
	defer rig.q.mu.Unlock()
	fn(rig.q)
}

// pushes are the lists the harness was given, as name:tier sorted.
func pushes(s *fakeLabSession) [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out [][]string
	for _, l := range s.mcpSets {
		var names []string
		for _, m := range l {
			names = append(names, m.GetName()+":"+m.GetTier().String())
		}
		slices.Sort(names)
		out = append(out, names)
	}
	return out
}

// pushedAny reports whether any list pushed names a server with this prefix.
func pushedAny(got [][]string, prefix string) bool {
	for _, l := range got {
		for _, e := range l {
			if strings.HasPrefix(e, prefix) {
				return true
			}
		}
	}
	return false
}

func callableBy(r *sessionRun, t *testing.T, name string) bool {
	t.Helper()
	// A personal call is judged by the turn's requester: alice's turn is open.
	setTurn(r, true, turnPrompt(1, alice, true, true, false))
	res, _, _ := r.mcpCheck(t.Context(), name)
	return res != nil
}

// Every tier, every change: the running run is given the new list, its set
// follows, and a server turned off or deleted stops being callable.
// Kills: dropping the project hook (assertion), dropping the tier mapping
// (assertion: tier text), dropping the set replacement (assertion on
// mcpAllows), dropping the push (assertion: no list).
func TestMCPChangeReachesARunAtEveryTier(t *testing.T) {
	t.Parallel()
	cases := []struct {
		tier, name string
		want       harnessv1.McpTier
	}{
		{MCPTierInstall, "inst_srv", harnessv1.McpTier_MCP_TIER_INSTALL},
		{MCPTierOrganization, "org_srv", harnessv1.McpTier_MCP_TIER_ORGANIZATION},
		{MCPTierProject, "proj_srv", harnessv1.McpTier_MCP_TIER_PROJECT},
		{MCPTierPersonal, "my_srv", harnessv1.McpTier_MCP_TIER_PERSONAL},
	}
	for _, c := range cases {
		t.Run(c.tier, func(t *testing.T) {
			t.Parallel()
			rig := newPushRig(t, true)
			row := pushRow(t, c.name, true)
			scope := pgtype.UUID{}
			if c.tier == MCPTierProject {
				scope = mustUUID(t, rig.partRig.project)
			}
			put := func(enabled bool) {
				row.Enabled = enabled
				rig.edit(func(q *fakeMCPQueries) {
					if c.tier == MCPTierPersonal {
						q.personal[alice] = []sqlc.ProjectMcpServer{row}
						return
					}
					q.rows[c.name] = row
					q.tiers[c.name] = c.tier
				})
			}
			drop := func() {
				rig.edit(func(q *fakeMCPQueries) {
					delete(q.rows, c.name)
					delete(q.personal, alice)
				})
			}
			want := c.name + ":" + c.want.String()
			// create
			put(true)
			rig.api.MCPChanged(t.Context(), scope)
			if got := pushes(rig.s); len(got) != 1 || !slices.Contains(got[0], want) || !slices.Contains(got[0], "docs:MCP_TIER_PROJECT") {
				t.Fatalf("after create the harness was given %v, want %s with docs", got, want)
			}
			if !rig.r.mcpAllows(c.name) || !callableBy(rig.r, t, c.name) {
				t.Fatal("a created server is not callable")
			}
			// disable
			put(false)
			rig.api.MCPChanged(t.Context(), scope)
			if got := pushes(rig.s); len(got) != 2 || slices.Contains(got[1], want) || !slices.Contains(got[1], "docs:MCP_TIER_PROJECT") {
				t.Fatalf("after disable the harness was given %v", got)
			}
			if rig.r.mcpAllows(c.name) || callableBy(rig.r, t, c.name) {
				t.Fatal("a disabled server is still callable")
			}
			// enable
			put(true)
			rig.api.MCPChanged(t.Context(), scope)
			if got := pushes(rig.s); len(got) != 3 || !slices.Contains(got[2], want) {
				t.Fatalf("after enable the harness was given %v", got)
			}
			if !callableBy(rig.r, t, c.name) {
				t.Fatal("an enabled server is not callable")
			}
			// delete
			drop()
			rig.api.MCPChanged(t.Context(), scope)
			if got := pushes(rig.s); len(got) != 4 || slices.Contains(got[3], want) {
				t.Fatalf("after delete the harness was given %v", got)
			}
			if rig.r.mcpAllows(c.name) || callableBy(rig.r, t, c.name) {
				t.Fatal("a deleted server is still callable")
			}
		})
	}
}

// A project override that turns an inherited server off is a disable too: the
// recompute reads the effective list.
// Kills: reading the raw rows instead of the effective list (assertion).
func TestMCPChangeFollowsAProjectOverride(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, true)
	rig.edit(func(q *fakeMCPQueries) {
		q.rows["org_srv"] = pushRow(t, "org_srv", true)
		q.tiers["org_srv"] = MCPTierOrganization
	})
	rig.api.MCPChanged(t.Context(), rig.project())
	rig.edit(func(q *fakeMCPQueries) { q.off["org_srv"] = true })
	rig.api.MCPChanged(t.Context(), rig.project())
	got := pushes(rig.s)
	if len(got) != 2 || !slices.Contains(got[0], "org_srv:MCP_TIER_ORGANIZATION") || slices.Contains(got[1], "org_srv:MCP_TIER_ORGANIZATION") {
		t.Fatalf("pushes %v, want the server in the first and out of the second", got)
	}
}

// A harness without the capability is sent nothing and keeps its tools: a
// server added is not put in its set, and one turned off leaves the set at
// once, so it stays refused even if the registry says it is enabled again.
// Kills: pushing without the capability check (assertion: a list sent),
// letting an add into the set (assertion), skipping the shrink (assertion on
// the refusal after the re-enable).
func TestMCPChangeOldHarnessGetsNoPushButIsStillRefused(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, false)
	rig.edit(func(q *fakeMCPQueries) { q.rows["new_srv"] = pushRow(t, "new_srv", true) })
	rig.api.MCPChanged(t.Context(), rig.project())
	if got := pushes(rig.s); len(got) != 0 {
		t.Fatalf("an old harness was given %v", got)
	}
	if rig.r.mcpAllows("new_srv") || callableBy(rig.r, t, "new_srv") {
		t.Error("an old harness's set took a server it has no tool for")
	}
	// The pushed session.md lists what the run can use, so it never names a
	// server the old harness has no tool for (IMM-2776).
	ctxHas := func(sub string) bool {
		rig.s.mu.Lock()
		defer rig.s.mu.Unlock()
		for _, d := range rig.s.ctxDocs {
			if strings.Contains(d, sub) {
				return true
			}
		}
		return false
	}
	if ctxHas("new_srv") {
		t.Error("session.md lists a server the old harness never took")
	}
	rig.edit(func(q *fakeMCPQueries) { r := q.rows["docs"]; r.Enabled = false; q.rows["docs"] = r })
	rig.api.MCPChanged(t.Context(), rig.project())
	if rig.r.mcpAllows("docs") || callableBy(rig.r, t, "docs") {
		t.Error("a disabled server is still allowed to an old harness")
	}
	if ctxHas("new_srv") {
		t.Error("session.md lists a server the old harness never took, after a shrink")
	}
	// Enabled again in the registry with no recompute in between: the set
	// alone keeps it out, which is what "at once, whatever the harness" means.
	rig.edit(func(q *fakeMCPQueries) { r := q.rows["docs"]; r.Enabled = true; q.rows["docs"] = r })
	if callableBy(rig.r, t, "docs") {
		t.Error("the set did not shrink: a re-enabled server is callable without a recompute")
	}
	if got := pushes(rig.s); len(got) != 0 {
		t.Fatalf("an old harness was given %v", got)
	}
}

// Every change is pushed, even one that leaves the list as it was: an edit of
// a server's url or header changes no name, and the harness drops its cached
// tools/list on any push (IMM-2775).
// Kills: skipping a push when the list is unchanged (assertion: no list).
func TestMCPChangeEditWithTheSameListIsStillPushed(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, true)
	rig.api.MCPChanged(t.Context(), rig.project())
	rig.api.MCPChanged(t.Context(), rig.project())
	got := pushes(rig.s)
	if len(got) != 2 || !slices.Equal(got[0], []string{"docs:MCP_TIER_PROJECT"}) || !slices.Equal(got[1], got[0]) {
		t.Fatalf("pushes %v, want the same list twice", got)
	}
}

// The set is updated before the push, so a tools/list made right after the
// push resolves against the new set.
// Kills: pushing before replacing the set (assertion: the set seen at push time).
func TestMCPChangeUpdatesTheSetBeforeThePush(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, true)
	var seen bool
	probe := &orderSession{fakeLabSession: rig.s, onSet: func() { seen = rig.r.mcpAllows("a_srv") }}
	rig.r.mu.Lock()
	rig.r.session = probe
	rig.r.mu.Unlock()
	rig.edit(func(q *fakeMCPQueries) { q.rows["a_srv"] = pushRow(t, "a_srv", true) })
	rig.api.MCPChanged(t.Context(), rig.project())
	if !seen {
		t.Fatal("the push went out before the run's set held the new server")
	}
}

type orderSession struct {
	*fakeLabSession
	onSet func()
}

func (o *orderSession) SetMcpServers(ctx context.Context, s []*harnessv1.McpServer) error {
	o.onSet()
	return o.fakeLabSession.SetMcpServers(ctx, s)
}

// A registry that cannot be read leaves the run as it is.
// Kills: applying an empty list on a read error (assertion).
func TestMCPChangeReadFailureLeavesTheRunAlone(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, true)
	rig.edit(func(q *fakeMCPQueries) { q.listErr = errors.New("db down") })
	rig.api.MCPChanged(t.Context(), rig.project())
	if got := pushes(rig.s); len(got) != 0 || !rig.r.mcpAllows("docs") {
		t.Fatalf("a failed read changed the run: pushes %v, docs allowed %v", got, rig.r.mcpAllows("docs"))
	}
}

// A project's change reaches only that project's runs; any other change
// reaches every run. An unattended run has no servers either way.
// Kills: reaching every run on a project change (assertion), dropping the
// unattended guard (assertion).
func TestMCPChangeScope(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, true)
	start := func(project pgtype.UUID, unattended bool) (*sessionRun, *fakeLabSession) {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		p := labPlan{
			cfg: LabConfig{Harness: LabHarnessClaude, Model: "claude-test"}, secret: []byte(convSecret),
			env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
			harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}}, mcpServers: []string{"docs"},
			mcpLaunch: mcpLaunch{starter: alice, unattended: unattended},
		}
		row := sqlc.Session{ID: id, ProjectID: project, Status: SessionRunning, Generation: 1, CreatedBy: alice, Unattended: unattended}
		rig.db.mu.Lock()
		rig.db.convs[id] = row
		rig.db.mu.Unlock()
		r, err := rig.api.runner.startSession(row, p, "go", nil)
		if err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "hello", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.helloed })
		s := r.session.(*fakeLabSession)
		s.mu.Lock()
		s.mcpCapable = true
		s.mu.Unlock()
		return r, s
	}
	other, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	_, otherS := start(other, false)
	_, unattendedS := start(rig.project(), true)
	rig.edit(func(q *fakeMCPQueries) { q.rows["a_srv"] = pushRow(t, "a_srv", true) })
	rig.api.MCPChanged(t.Context(), rig.project())
	if got := pushes(rig.s); len(got) != 1 {
		t.Errorf("the project's own run was given %v", got)
	}
	if got := pushes(otherS); len(got) != 0 {
		t.Errorf("another project's run was given %v by a project change", got)
	}
	if got := pushes(unattendedS); len(got) != 0 {
		t.Errorf("an unattended run was given %v", got)
	}
	rig.api.MCPChanged(t.Context(), pgtype.UUID{})
	if got := pushes(otherS); len(got) != 1 {
		t.Errorf("an install, organization or personal change did not reach another project's run: %v", got)
	}
	if got := pushes(unattendedS); len(got) != 0 {
		t.Errorf("an unattended run was given %v", got)
	}
}

// Child sessions of the project are pushed too, and they get the starter's
// personal servers under the same rules (they inherit the launch).
// Kills: reaching only root runs (assertion on the child).
func TestMCPChangeReachesChildSessions(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, true)
	cid, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	row := sqlc.Session{ID: cid, ProjectID: rig.project(), Status: SessionRunning, Generation: 1, CreatedBy: alice, ParentSessionID: mustUUID(t, rig.id)}
	rig.db.mu.Lock()
	rig.db.convs[cid] = row
	rig.db.mu.Unlock()
	p := labPlan{
		cfg: LabConfig{Harness: LabHarnessClaude, Model: "claude-test"}, secret: []byte(convSecret),
		env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}}, mcpServers: []string{"docs"},
		mcpLaunch: mcpLaunch{starter: alice},
	}
	// The child's turn stays open: a child that is not owed to its parent ends
	// after its turn (IMM-3101), and the push is to a live run.
	rig.launcher.onPrompt = func(*fakeLabSession, string) {}
	child, err := rig.api.runner.startSession(row, p, "go", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "hello", func() bool { child.mu.Lock(); defer child.mu.Unlock(); return child.helloed })
	cs := child.session.(*fakeLabSession)
	cs.mu.Lock()
	cs.mcpCapable = true
	cs.mu.Unlock()
	rig.edit(func(q *fakeMCPQueries) { q.personal[alice] = []sqlc.ProjectMcpServer{pushRow(t, "my_srv", true)} })
	rig.api.MCPChanged(t.Context(), rig.project())
	for name, s := range map[string]*fakeLabSession{"root": rig.s, "child": cs} {
		got := pushes(s)
		if len(got) != 1 || !slices.Contains(got[0], "my_srv:MCP_TIER_PERSONAL") {
			t.Errorf("the %s was given %v, want the owner's personal server", name, got)
		}
	}
}

// Personal servers are the starter's alone: someone else's new server does not
// reach alice's run, and a server created before a run had any gives the run
// its owner so the proxy resolves it.
// Kills: resolving personal servers for the pushing user (assertion), not
// setting the owner (assertion: not callable).
func TestMCPChangePersonalServersAreTheStartersAlone(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, true)
	rig.edit(func(q *fakeMCPQueries) { q.personal[bob] = []sqlc.ProjectMcpServer{pushRow(t, "my_bob", true)} })
	rig.api.MCPChanged(t.Context(), pgtype.UUID{})
	if got := pushes(rig.s); pushedAny(got, "my_") || callableBy(rig.r, t, "my_bob") {
		t.Fatalf("bob's server reached alice's run: pushes %v", got)
	}
	if rig.r.mcpOwnerNow() != "" {
		t.Fatalf("owner %q before alice has a personal server", rig.r.mcpOwnerNow())
	}
	rig.edit(func(q *fakeMCPQueries) { q.personal[alice] = []sqlc.ProjectMcpServer{pushRow(t, "my_alice", true)} })
	rig.api.MCPChanged(t.Context(), pgtype.UUID{})
	if rig.r.mcpOwnerNow() != alice || !callableBy(rig.r, t, "my_alice") || callableBy(rig.r, t, "my_bob") {
		t.Fatalf("owner %q, alice's callable %v", rig.r.mcpOwnerNow(), callableBy(rig.r, t, "my_alice"))
	}
}

// Someone joining changes nothing about the list (IMM-2782): the personal
// server stays listed and allowed, one created after the join is attached, and
// the person who joined is stopped per call by the requester check instead
// (mcprequester_test.go).
// Kills: a participants rule left in the recompute (assertion: the server
// leaves the list).
func TestMCPChangeIgnoresWhoJoined(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, true)
	rig.authz.setFor(bob, grantsIn(rig.partRig.project, convCreate, convRead, msgCreate, msgRead, convPatch))
	rig.edit(func(q *fakeMCPQueries) { q.personal[alice] = []sqlc.ProjectMcpServer{pushRow(t, "my_alice", true)} })
	rig.api.MCPChanged(t.Context(), pgtype.UUID{})
	if !rig.r.mcpAllows("my_alice") {
		t.Fatal("the owner alone does not have their server")
	}
	if rec := rig.invite(t, alice, rig.id, bob); rec.Code != http.StatusCreated {
		t.Fatalf("invite = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.post(t, bob, ConversationParticipantJoinPath, rig.id); rec.Code != http.StatusOK {
		t.Fatalf("join = %d: %s", rec.Code, rec.Body)
	}
	rig.edit(func(q *fakeMCPQueries) {
		q.rows["a_srv"] = pushRow(t, "a_srv", true)
		q.personal[alice] = append(q.personal[alice], pushRow(t, "my_late", true))
	})
	rig.api.MCPChanged(t.Context(), pgtype.UUID{})
	got := pushes(rig.s)
	last := got[len(got)-1]
	if !slices.Contains(last, "my_alice:MCP_TIER_PERSONAL") || !slices.Contains(last, "my_late:MCP_TIER_PERSONAL") || !rig.r.mcpAllows("my_alice") || !rig.r.mcpAllows("my_late") {
		t.Fatalf("after a join the list is %v, want the personal servers kept and the new one added", last)
	}
}

// A harness that has not said Hello may still be capable: the list is given
// to the session, which holds it until the attach.
// Kills: treating an unknown capability as none (assertion: no list).
func TestMCPChangeBeforeHelloIsGivenToTheSession(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, false)
	rig.edit(func(q *fakeMCPQueries) { q.rows["a_srv"] = pushRow(t, "a_srv", true) })
	s := &fakeLabSession{}
	r := &sessionRun{id: rig.r.id, idStr: rig.r.idStr, projectID: rig.r.projectID, mcpAllowed: mcpSet([]string{"docs"}),
		mcpLaunch: mcpLaunch{starter: alice}, session: s, helloC: make(chan struct{}), log: rig.r.log}
	rig.api.refreshRunMCP(t.Context(), r)
	if got := pushes(s); len(got) != 1 || !r.mcpAllows("a_srv") {
		t.Fatalf("before Hello: pushes %v, allowed %v", got, r.mcpAllows("a_srv"))
	}
}

// Each registry tells the sessions after a create, a change and a delete, and
// not after a refused write. A project's server names its project; an
// organization's or the install's names none (it may reach any project).
// Kills: dropping a hook call at create, patch or delete (assertion: count),
// calling it before the write is refused (assertion on the refused create).
func TestProjectMCPRegistryTellsTheSessions(t *testing.T) {
	rig := newMCPRegistryRig(t)
	var told []pgtype.UUID
	rig.api.mcpChanged = func(_ context.Context, p pgtype.UUID) { told = append(told, p) }
	pid := mustUUID(t, rig.project)
	rec := rig.do(http.MethodPost, mcpListPath(rig.project), `{"name":"fresh","url":"https://api.example.com/mcp","auth_kind":"none"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %d %s", rec.Code, rec.Body)
	}
	s := decodeMCP(t, rec)
	if rec := rig.do(http.MethodPatch, mcpPath(rig.project, s.ID), `{"enabled":false}`); rec.Code != http.StatusOK {
		t.Fatalf("patch %d %s", rec.Code, rec.Body)
	}
	if rec := rig.do(http.MethodDelete, mcpPath(rig.project, s.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete %d", rec.Code)
	}
	if len(told) != 3 || told[0] != pid || told[1] != pid || told[2] != pid {
		t.Fatalf("told %v, want the project three times", told)
	}
	if rec := rig.do(http.MethodPost, mcpListPath(rig.project), `{"name":"bad name","url":"https://api.example.com/mcp","auth_kind":"none"}`); rec.Code == http.StatusCreated {
		t.Fatal("a bad name was created")
	}
	if len(told) != 3 {
		t.Errorf("a refused create told the sessions: %v", told)
	}
}

func TestTieredMCPRegistryTellsTheSessions(t *testing.T) {
	for _, tc := range []string{MCPTierOrganization, MCPTierInstall} {
		t.Run(tc, func(t *testing.T) {
			rig := newTieredRig(t)
			var told []pgtype.UUID
			rig.api.mcpChanged = func(_ context.Context, p pgtype.UUID) { told = append(told, p) }
			base := AdminMCPServersPath
			if tc == MCPTierOrganization {
				base = rig.orgPath(rig.orgA, "")
			}
			rec := rig.do(http.MethodPost, base, tierBody)
			if rec.Code != http.StatusCreated {
				t.Fatalf("create %d %s", rec.Code, rec.Body)
			}
			s := decodeServer(t, rec.Body.String())
			if rec := rig.do(http.MethodPatch, base+"/"+s.ID, `{"enabled":false}`); rec.Code != http.StatusOK {
				t.Fatalf("patch %d %s", rec.Code, rec.Body)
			}
			if rec := rig.do(http.MethodDelete, base+"/"+s.ID, ""); rec.Code != http.StatusNoContent {
				t.Fatalf("delete %d", rec.Code)
			}
			if len(told) != 3 {
				t.Fatalf("told %d times, want 3", len(told))
			}
			for _, p := range told {
				if p.Valid {
					t.Errorf("a %s server named project %v", tc, p)
				}
			}
			if rec := rig.do(http.MethodDelete, base+"/"+s.ID, ""); rec.Code != http.StatusNotFound || len(told) != 3 {
				t.Errorf("a refused delete: %d, told %d times", rec.Code, len(told))
			}
		})
	}
}

// An unattended run has no servers, whatever changes.
// Kills: dropping the unattended guard (assertion: a list sent).
func TestMCPChangeUnattendedRunGetsNothing(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, true)
	s := &fakeLabSession{mcpCapable: true}
	r := &sessionRun{id: rig.r.id, idStr: rig.r.idStr, projectID: rig.r.projectID, unattended: true, mcpAllowed: map[string]bool{},
		mcpLaunch: mcpLaunch{starter: alice, unattended: true}, session: s, helloC: make(chan struct{}), log: rig.r.log}
	close(r.helloC)
	rig.api.refreshRunMCP(t.Context(), r)
	if got := pushes(s); len(got) != 0 || r.mcpAllows("docs") {
		t.Fatalf("an unattended run was given %v", got)
	}
}

// Turning a switch off recomputes the running sessions: the owner's personal
// servers leave the list and the set at once, not at the next restart.
// Kills: dropping the hook call in SetOrganization (assertion: still listed),
// dropping it in SetProject (assertion), passing the wrong project (assertion
// on the project's own run).
func TestMCPChangeSwitchesTakeEffectAtOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"organization", "project"} {
		t.Run(c, func(t *testing.T) {
			t.Parallel()
			rig := newPushRig(t, true)
			rig.edit(func(q *fakeMCPQueries) { q.personal[alice] = []sqlc.ProjectMcpServer{pushRow(t, "my_alice", true)} })
			rig.api.MCPChanged(t.Context(), pgtype.UUID{})
			if !callableBy(rig.r, t, "my_alice") {
				t.Fatal("the personal server is not attached before the switch is turned off")
			}
			rig.db.mu.Lock()
			rig.db.personalSwitches = map[pgtype.UUID]sqlc.GetProjectPersonalMCPSwitchesRow{
				rig.project(): {IsPersonal: true, OrganizationExplicit: tri(boolPtr(c != "organization")), ProjectExplicit: tri(boolPtr(c != "project"))},
			}
			rig.db.mu.Unlock()
			sw := (&PersonalMCPSwitchAPI{store: &switchStore{}, log: zap.NewNop()}).WithMCPChanged(rig.api.MCPChanged)
			ctx := signedInSwitch(t.Context())
			var err error
			if c == "organization" {
				in := &SetOrganizationPersonalMCPInput{OrgID: switchOrg}
				_, err = sw.SetOrganization(ctx, in)
			} else {
				in := &SetProjectPersonalMCPInput{ProjectID: uuidString(rig.project())}
				_, err = sw.SetProject(ctx, in)
			}
			if err != nil {
				t.Fatal(err)
			}
			got := pushes(rig.s)
			if last := got[len(got)-1]; pushedAny([][]string{last}, "my_alice") || rig.r.mcpAllows("my_alice") || callableBy(rig.r, t, "my_alice") {
				t.Fatalf("after the %s switch was turned off the run still has the personal server: %v", c, last)
			}
		})
	}
}

// A client that disconnects does not stop the recompute.
// Kills: using the request's context (assertion: nothing pushed).
func TestMCPChangeSurvivesACancelledRequest(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, true)
	rig.edit(func(q *fakeMCPQueries) { q.rows["a_srv"] = pushRow(t, "a_srv", true) })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rig.api.MCPChanged(ctx, rig.project())
	if got := pushes(rig.s); len(got) != 1 || !rig.r.mcpAllows("a_srv") {
		t.Fatalf("a cancelled request stopped the recompute: %v", got)
	}
}

// An MCP change re-renders session.md from the run's launch facts and the new
// set (IMM-2776), and only a change in the text is sent.
// Kills: dropping the setSessionMCP call in refreshRunMCP (assertion: no document).
func TestMCPChangeRefreshesSessionContext(t *testing.T) {
	t.Parallel()
	rig := newPushRig(t, true)
	docs := func() []string {
		rig.s.mu.Lock()
		defer rig.s.mu.Unlock()
		return append([]string(nil), rig.s.ctxDocs...)
	}
	rig.api.MCPChanged(t.Context(), rig.project())
	if got := docs(); len(got) != 0 {
		t.Fatalf("an unchanged set sent %d session.md documents, want 0", len(got))
	}
	rig.edit(func(q *fakeMCPQueries) {
		q.rows["proj_srv"] = pushRow(t, "proj_srv", true)
		q.tiers["proj_srv"] = MCPTierProject
	})
	rig.api.MCPChanged(t.Context(), rig.project())
	got := docs()
	if len(got) != 1 || !strings.Contains(got[0], "mcp__proj_srv__*") || !strings.Contains(got[0], "mcp__docs__*") || !strings.Contains(got[0], "Project: ") {
		t.Fatalf("session.md documents after adding a server: %v", got)
	}
	rig.edit(func(q *fakeMCPQueries) { delete(q.rows, "proj_srv") })
	rig.api.MCPChanged(t.Context(), rig.project())
	if got = docs(); len(got) != 2 || strings.Contains(got[1], "proj_srv") {
		t.Fatalf("session.md after removing the server: %v", got)
	}
}
