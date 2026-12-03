package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// IMM-2747: the launch rules of personal MCP servers (docs/mcp-servers.md,
// "Personal servers"). The SQL of the opt-in and of the owner's list is
// exercised against Postgres in personalmcplaunch_db_test.go.

// personalSource is the rig's MCPStore.PersonalLaunch: servers by owner, and
// the owners it was asked for.
type personalSource struct {
	mu      sync.Mutex
	servers map[string][]string
	names   map[string]string
	err     error
	asked   []string
}

func (p *personalSource) list(_ context.Context, owner string) ([]string, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = append(p.asked, owner)
	if p.err != nil {
		return nil, "", p.err
	}
	return p.servers[owner], p.names[owner], nil
}

func (p *personalSource) askedFor() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.asked)
}

// withPersonal wires the shared list (docs) and the personal source into api.
func withPersonal(api *SessionAPI, src *personalSource) {
	api.WithMCPServers(func(context.Context, pgtype.UUID) ([]string, error) { return []string{"docs"}, nil })
	api.WithPersonalMCPServers(src.list)
}

func newPersonalSource() *personalSource {
	return &personalSource{
		// A token's and an empty starter's servers exist only so that the
		// guards against them can be seen to work.
		servers: map[string][]string{alice: {"my_gmail", "my_notes"}, bob: {"my_bank"}, "token:ci": {"my_tok"}, "": {"my_none"}},
		names:   map[string]string{alice: "Alice", bob: "Bob", "token:ci": "CI", "": "Nobody"},
	}
}

func notices(ns []SessionNotice) []string {
	var out []string
	for _, n := range ns {
		out = append(out, n.Code+": "+n.Text)
	}
	return out
}

// TestPersonalMCPNamesRules is every guard of personalMCPNames, one row each.
// Who else is in the session is not a guard (IMM-2782): the rows with other
// people list the servers as before, because each call is judged by its
// requester instead (mcprequester_test.go).
// Kills (each guard dropped, in the order of the rows): lists a token's or an
// ownerless session's servers (assertion), an unattended one's (assertion),
// and lists them when the source failed (assertion).
func TestPersonalMCPNamesRules(t *testing.T) {
	t.Parallel()
	type row struct {
		name   string
		l      mcpLaunch
		hook   func(*personalSource)
		nilAPI bool
		want   []string
		note   []string
	}
	attached := []string{"personal_mcp_attached: this session uses Alice's my_gmail", "personal_mcp_attached: this session uses Alice's my_notes"}
	both := []string{"my_gmail", "my_notes"}
	for _, c := range []row{
		{name: "a create", l: mcpLaunch{starter: alice}, want: both, note: attached},
		{name: "a relaunch of the starter's session", l: mcpLaunch{starter: alice}, want: both, note: attached},
		{name: "a token's session", l: mcpLaunch{starter: "token:ci"}},
		{name: "no starter", l: mcpLaunch{}},
		{name: "unattended", l: mcpLaunch{starter: alice, unattended: true}},
		{name: "the owner has none", l: mcpLaunch{starter: carol}},
		{name: "the source fails", l: mcpLaunch{starter: alice}, hook: func(p *personalSource) { p.err = errors.New("db down") }},
		{name: "no source wired", l: mcpLaunch{starter: alice}, nilAPI: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newConvAPIRig(t, nil)
			src := newPersonalSource()
			if c.hook != nil {
				c.hook(src)
			}
			if !c.nilAPI {
				withPersonal(rig.api, src)
			}
			got, ns := rig.api.personalMCPNames(t.Context(), pgtype.UUID{}, c.l)
			if !slices.Equal(got, c.want) {
				t.Errorf("names = %v, want %v", got, c.want)
			}
			if !slices.Equal(notices(ns), c.note) {
				t.Errorf("notices = %q, want %q", notices(ns), c.note)
			}
		})
	}
}

// A launch lists the shared servers and the personal ones together, and a
// failure to read the shared list is the launch's usual one.
func TestLaunchMCPNamesJoinsBothTiers(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	withPersonal(rig.api, newPersonalSource())
	names, ns, _, err := rig.api.launchMCPNames(t.Context(), pgtype.UUID{}, mcpLaunch{starter: alice})
	if err != nil || !slices.Equal(names, []string{"docs", "my_gmail", "my_notes"}) || len(ns) != 2 {
		t.Fatalf("names = %v, notices = %v, err = %v", names, ns, err)
	}
	rig.api.WithMCPServers(func(context.Context, pgtype.UUID) ([]string, error) { return nil, errors.New("db down") })
	if _, _, _, err := rig.api.launchMCPNames(t.Context(), pgtype.UUID{}, mcpLaunch{starter: alice}); err == nil {
		t.Fatal("a failed shared list did not fail the read")
	}
}

// launchedEnv is HUDDLE_MCP_SERVERS of the n-th harness launched.
func launchedEnv(rig *convAPIRig, n int) (string, bool) {
	all := rig.launcher.all()
	if n >= len(all) {
		return "", false
	}
	v, ok := all[n].spec.Env[MCPServersEnv]
	return v, ok
}

// noticeTexts are the stored notices of session id with the given code.
func (rig *convAPIRig) noticeTexts(t *testing.T, id, code string) []string {
	t.Helper()
	var out []string
	for _, e := range rig.eventsAs(t, "", id) {
		if e.Kind != noticeEventKind {
			continue
		}
		b, _ := json.Marshal(e.Event)
		var body map[string]SessionNotice
		if json.Unmarshal(b, &body) == nil && body["notice"].Code == code {
			out = append(out, body["notice"].Text)
		}
	}
	return out
}

// TestPersonalMCPAttachesToTheStartersSession: a session a person starts is
// launched with that person's personal servers beside the project's, under the
// prefixed names, every notice says whose they are, and the session read lists
// them. Another user's servers are never asked for.
func TestPersonalMCPAttachesToTheStartersSession(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	src := newPersonalSource()
	withPersonal(rig.api, src)
	rig.api.runner.mcp = &mcpProxy{servers: &fakeMCPServers{servers: map[string]MCPServerConfig{
		"docs": {Enabled: true, Status: MCPStatusConnected}, "my_gmail": {Enabled: true, Status: MCPStatusConnected}, "my_notes": {Enabled: true},
	}}, client: &fakeMCPClient{}}
	id := rig.started(t)
	if got, _ := launchedEnv(rig.convAPIRig, 0); got != "docs,my_gmail,my_notes" {
		t.Fatalf("%s = %q, want the project's server and the starter's two", MCPServersEnv, got)
	}
	want := []string{"this session uses Alice's my_gmail", "this session uses Alice's my_notes"}
	waitUntil(t, "the attach notices", func() bool {
		return slices.Equal(rig.noticeTexts(t, id, NoticePersonalMCPAttached), want)
	})
	// Bob reads the same notices: they are session events.
	if got := rig.get(t, id).Body.Conversation.MCPServers; len(got) != 3 {
		t.Errorf("mcp_servers = %+v, want three", got)
	}
	if asked := src.askedFor(); !slices.Contains(asked, alice) || slices.Contains(asked, bob) {
		t.Errorf("personal servers asked for %v, want the starter's only", asked)
	}
}

// TestPersonalMCPOfAnotherStartersSession: bob's session gets bob's servers and
// never alice's, whoever is in it.
func TestPersonalMCPOfAnotherStartersSession(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	src := newPersonalSource()
	withPersonal(rig.api, src)
	b, _ := json.Marshal(map[string]string{"provider_id": rig.provider, "model": "claude-test", "message": "hi"})
	if rec := rig.as(t, bob, http.MethodPost, rig.partPath(ConversationsPath, ""), string(b)); rec.Code != http.StatusCreated {
		t.Fatalf("create as bob = %d: %s", rec.Code, rec.Body)
	}
	waitUntil(t, "the launch", func() bool { return len(rig.launcher.all()) == 1 })
	if got, _ := launchedEnv(rig.convAPIRig, 0); got != "docs,my_bank" {
		t.Fatalf("%s = %q, want bob's own server and not alice's", MCPServersEnv, got)
	}
	if asked := src.askedFor(); slices.Contains(asked, alice) {
		t.Errorf("alice's servers were asked for by a session bob started: %v", asked)
	}
}

// A child takes its parent's starter and unattended flag: it inherits the
// starter's personal servers under the same rules.
// Kills: dispatchChild passing the child's own (empty) starter (assertion).
func TestPersonalMCPChildInherits(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	withPersonal(rig.api, newPersonalSource())
	sendDispatch(rig.ps, "d1", "work")
	rig.ps.waitResult(t, "d1")
	child := rig.child(t)
	if child.CreatedBy != alice {
		t.Fatalf("child created_by = %q, want the parent's author", child.CreatedBy)
	}
	if got, _ := launchedEnv(rig.convAPIRig, 1); got != "docs,my_gmail,my_notes" {
		t.Fatalf("child %s = %q, want the starter's servers", MCPServersEnv, got)
	}
	waitUntil(t, "the child's notices", func() bool {
		return len(rig.noticeTexts(t, uuidString(child.ID), NoticePersonalMCPAttached)) == 2
	})
}

// An unattended session has no MCP servers and no notice about them.
func TestPersonalMCPUnattendedHasNone(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	withPersonal(rig.api, newPersonalSource())
	rig.launcher.caps = unattendedCaps()
	c := rig.createExtra(t, map[string]any{"unattended": true})
	waitUntil(t, "the launch", func() bool { return len(rig.launcher.all()) == 1 })
	if v, ok := launchedEnv(rig.convAPIRig, 0); ok {
		t.Fatalf("an unattended session was given %s = %q", MCPServersEnv, v)
	}
	if n := rig.noticeTexts(t, c.ID, NoticePersonalMCPAttached); len(n) != 0 {
		t.Errorf("an unattended session has attach notices %q", n)
	}
	if got := rig.api.sessionMCPServers(t.Context(), sqlc.Session{Unattended: true, CreatedBy: alice}, nil); got != nil {
		t.Errorf("an unattended session read lists %+v", got)
	}
}

// The proxy resolves a personal server for the run's starter and for nobody
// else, and keys its connection by the server's row, not by its name.
func TestMCPProxyResolvesPersonalServersForTheStarter(t *testing.T) {
	t.Parallel()
	rig := newMCPRig(t)
	pid := mustUUID(t, "00000000-0000-4000-8000-0000000000b1")
	q := &fakeMCPQueries{
		rows:     map[string]sqlc.ProjectMcpServer{},
		personal: map[string][]sqlc.ProjectMcpServer{alice: {{ID: pid, Name: "my_gmail", Url: "https://mail.example/mcp", Transport: "http", AuthKind: "none", Enabled: true}}},
	}
	rig.runner.mcp = &mcpProxy{servers: NewMCPStore(q, nil, nil), client: rig.client}
	runAs := func(starter string) *fakeLabSession {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		p := labPlan{
			cfg: LabConfig{Harness: LabHarnessClaude, Model: "claude-test"}, secret: []byte(convSecret),
			env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
			harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}}, mcpServers: []string{"my_gmail"},
			mcpOwner: starter,
		}
		r, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1, CreatedBy: starter}, p, "go", nil)
		if err != nil {
			t.Fatal(err)
		}
		rig.hello(t, r)
		return rig.sessionOf(t, r)
	}
	s := runAs(alice)
	s.send(mcpListMsg("a1", "my_gmail"))
	if res := s.waitMCPList(t, "a1"); res.GetErrorKind() != 0 {
		t.Fatalf("the starter's list = %+v, want tools", res)
	}
	rig.client.mu.Lock()
	if len(rig.client.keys) != 1 || rig.client.keys[0].Server != uuidString(pid) || rig.client.lists[0].URL != "https://mail.example/mcp" {
		t.Errorf("client keys %+v targets %+v, want the personal row's id and URL", rig.client.keys, rig.client.lists)
	}
	rig.client.mu.Unlock()
	// Bob's run names my_gmail in its launch config (by whatever means) and
	// finds nothing: the lookup is by its starter.
	b := runAs(bob)
	b.send(mcpListMsg("b1", "my_gmail"))
	if res := b.waitMCPList(t, "b1"); res.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED {
		t.Fatalf("bob's list = %+v, want not configured", res)
	}
	// A token's run has no owner at all.
	tk := runAs("token:ci")
	tk.send(mcpListMsg("t1", "my_gmail"))
	if res := tk.waitMCPList(t, "t1"); res.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED {
		t.Fatalf("a token run's list = %+v, want not configured", res)
	}
	if n := len(rig.client.lists); n != 1 {
		t.Errorf("%d upstream lists, want only the starter's", n)
	}
}

// MCPStore: the owner's launch list, the owner scoped lookup and the shadow.
func TestMCPStorePersonalLaunch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	q := &fakeMCPQueries{
		personal: map[string][]sqlc.ProjectMcpServer{
			alice: {
				{Name: "my_gmail", Enabled: true}, {Name: "my_off", Enabled: false}, {Name: "no_prefix", Enabled: true},
			},
			bob: {{Name: "my_bank", Enabled: true}},
		},
		users: map[string]sqlc.User{alice: {Subject: alice, Name: " Alice ", Email: "a@example.com"}, bob: {Subject: bob, Email: "b@example.com"}},
	}
	s := NewMCPStore(q, nil, nil)
	names, who, err := s.PersonalLaunch(ctx, alice)
	if err != nil || !slices.Equal(names, []string{"my_gmail"}) || who != "Alice" {
		t.Fatalf("alice = %v %q %v, want my_gmail only (enabled, prefixed) and a trimmed name", names, who, err)
	}
	if _, who, _ := s.PersonalLaunch(ctx, bob); who != "b@example.com" {
		t.Errorf("a user with no name is called %q, want the email", who)
	}
	q.users = nil
	if _, who, _ := s.PersonalLaunch(ctx, bob); who != "its owner" {
		t.Errorf("an unknown user is called %q, want a neutral name", who)
	}
	for _, owner := range []string{"", "token:ci", "nobody"} {
		if names, who, err := s.PersonalLaunch(ctx, owner); names != nil || who != "" || err != nil {
			t.Errorf("owner %q = %v %q %v, want nothing", owner, names, who, err)
		}
	}
	if slices.Contains(q.owners, "") || slices.Contains(q.owners, "token:ci") {
		t.Errorf("the registry was read for %v: an ownerless starter must not reach it", q.owners)
	}
	q.personalErr = errors.New("db down")
	if _, _, err := s.PersonalLaunch(ctx, alice); err == nil {
		t.Error("a failed read was swallowed")
	}
}

func TestMCPStoreLookupIsScopedToTheOwnerOfTheContext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pid := mustUUID(t, "00000000-0000-4000-8000-0000000000b2")
	q := &fakeMCPQueries{
		rows: map[string]sqlc.ProjectMcpServer{
			// A shared server that took the name before the reservation.
			"my_gmail": {Name: "my_gmail", Url: "https://shared.example/mcp", Enabled: true, AuthKind: "none"},
			"docs":     {Name: "docs", Url: "https://docs.example/mcp", Enabled: true, AuthKind: "none"},
		},
		personal: map[string][]sqlc.ProjectMcpServer{alice: {{ID: pid, Name: "my_gmail", Url: "https://mail.example/mcp", Transport: "http", AuthKind: "oauth", Enabled: true}}},
	}
	s := NewMCPStore(q, nil, nil)
	project := "00000000-0000-4000-8000-0000000000c1"
	// No owner: the shared server of that name, and the shared list has no personal row.
	cfg, ok, err := s.MCPServer(ctx, project, "my_gmail")
	if err != nil || !ok || cfg.URL != "https://shared.example/mcp" || cfg.Tier == MCPTierPersonal {
		t.Fatalf("no owner: %+v %v %v, want the shared server", cfg, ok, err)
	}
	names, _ := s.EnabledNames(ctx, mustUUID(t, project))
	if !slices.Equal(names, []string{"docs", "my_gmail"}) {
		t.Errorf("the project's list = %v, want the shared servers only", names)
	}
	// The starter: their own, shadowing the shared one.
	cfg, ok, err = s.MCPServer(withMCPOwner(ctx, alice), project, "my_gmail")
	if err != nil || !ok || cfg.URL != "https://mail.example/mcp" || cfg.Tier != MCPTierPersonal || cfg.ID != uuidString(pid) {
		t.Fatalf("alice: %+v %v %v, want her personal server", cfg, ok, err)
	}
	if _, ok := cfg.Credentials.(*mcpOAuthCredentials); !ok {
		t.Errorf("credentials = %T, want the owner's oauth grant", cfg.Credentials)
	}
	// Someone else: the shared server, never alice's.
	if cfg, _, _ = s.MCPServer(withMCPOwner(ctx, bob), project, "my_gmail"); cfg.URL != "https://shared.example/mcp" {
		t.Errorf("bob resolved %q, want the shared server", cfg.URL)
	}
	// A token or an empty starter names no owner.
	for _, who := range []string{"", "token:ci"} {
		if got := mcpOwnerOf(withMCPOwner(ctx, who)); got != "" {
			t.Errorf("owner of %q = %q, want none", who, got)
		}
	}
	// A failing personal read fails the lookup, not the privacy.
	q.personalErr = errors.New("db down")
	if _, _, err := s.MCPServer(withMCPOwner(ctx, alice), project, "docs"); err == nil {
		t.Error("a failed personal read was swallowed")
	}
	// A personal server's status is never written by the shared path.
	q.personalErr = nil
	if err := s.SetMCPServerStatus(ctx, MCPStatusChange{ProjectID: project, ServerID: uuidString(pid), Tier: MCPTierPersonal, Status: MCPStatusError, Kind: MCPDetailUnreachable}); err != nil || len(q.sets) != 0 || len(q.shared) != 0 {
		t.Errorf("a personal status write reached the store: %v %v %v", err, q.sets, q.shared)
	}
}

// An unattended session stores no personal MCP notice even if a plan carries
// one, and the session read of a session with no run shows the status of the
// starter's personal server, which only the owner-scoped lookup can find.
// Kills: dropping the unattended skip in launchSession (assertion), dropping
// withMCPOwner from the session read (assertion: the status reads unavailable).
func TestPersonalMCPUnattendedStoresNoNoticeAndViewUsesTheOwner(t *testing.T) {
	t.Parallel()
	rig := newMCPRig(t)
	id, _ := newUUID()
	p := labPlan{
		cfg: LabConfig{Harness: LabHarnessClaude, Model: "claude-test"}, secret: []byte(convSecret),
		env:        map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		harness:    LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
		mcpNotices: []SessionNotice{{Code: NoticePersonalMCPAttached, Text: "x"}},
	}
	r, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1, Unattended: true, CreatedBy: alice}, p, "go", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	for _, e := range r.pending {
		if e.kind == noticeEventKind && strings.Contains(string(e.event), NoticePersonalMCPAttached) {
			t.Errorf("an unattended session stored %s", e.event)
		}
	}
	r.mu.Unlock()

	// The view: no run here, so the next launch's list, with each status.
	pid := mustUUID(t, "00000000-0000-4000-8000-0000000000b3")
	q := &fakeMCPQueries{personal: map[string][]sqlc.ProjectMcpServer{alice: {{ID: pid, Name: "my_gmail", Url: "https://mail.example/mcp", Transport: "http", AuthKind: "none", Enabled: true, Status: MCPStatusConnected}}}}
	api := newConvAPIRig(t, nil).api
	api.runner.mcp = &mcpProxy{servers: NewMCPStore(q, nil, nil), client: &fakeMCPClient{}}
	withPersonal(api, newPersonalSource())
	got := api.sessionMCPServers(t.Context(), sqlc.Session{CreatedBy: alice, ProjectID: mustUUID(t, "00000000-0000-4000-8000-0000000000c2")}, nil)
	want := []ConversationMCPServer{{"docs", "unavailable"}, {"my_gmail", "connected"}, {"my_notes", "unavailable"}}
	if !slices.Equal(got, want) {
		t.Errorf("session read = %+v, want %+v", got, want)
	}
}

// personalRefusalRig is a partRig whose launched session has alice's personal
// server my_gmail callable through the proxy.
func personalRefusalRig(t *testing.T) (*partRig, string) {
	t.Helper()
	rig := newPartRig(t)
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch))
	withPersonal(rig.api, newPersonalSource())
	q := &fakeMCPQueries{rows: map[string]sqlc.ProjectMcpServer{"docs": {ID: mustUUID(t, "00000000-0000-4000-8000-0000000000b6"), Name: "docs", Url: "https://docs.example/mcp", Transport: "http", AuthKind: "none", Enabled: true}},
		personal: map[string][]sqlc.ProjectMcpServer{alice: {{ID: mustUUID(t, "00000000-0000-4000-8000-0000000000b5"), Name: "my_gmail", Url: "https://mail.example/mcp", Transport: "http", AuthKind: "none", Enabled: true}}}}
	rig.api.runner.mcp = &mcpProxy{servers: NewMCPStore(q, nil, nil), client: &fakeMCPClient{}}
	return rig, rig.started(t)
}

func personalCallable(t *testing.T, rig *partRig, id string) bool {
	return callable(t, rig, id, "my_gmail")
}

func callable(t *testing.T, rig *partRig, id, server string) bool {
	t.Helper()
	r := rig.api.runner.activeSession(id)
	if r == nil {
		t.Fatal("no run")
	}
	res, _, _ := r.mcpCheck(t.Context(), server)
	return res != nil
}

// startPersonalRun starts a run owned by alice with the personal server, as a
// child of parent (a session id) or a root when parent is empty. The parent is
// on the row before the launch, so the run's parentID is never written later.
func startPersonalRun(t *testing.T, rig *partRig, parent string) (*sessionRun, sqlc.Session) {
	t.Helper()
	cid, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	p := labPlan{
		cfg: LabConfig{Harness: LabHarnessClaude, Model: "claude-test"}, secret: []byte(convSecret),
		env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}}, mcpServers: []string{"my_gmail"},
		mcpOwner: alice,
	}
	row := sqlc.Session{ID: cid, ProjectID: mustUUID(t, rig.project), Status: SessionRunning, Generation: 1, CreatedBy: alice}
	if parent != "" {
		row.ParentSessionID = mustUUID(t, parent)
	}
	rig.db.mu.Lock()
	rig.db.convs[cid] = row
	rig.db.mu.Unlock()
	r, err := rig.api.runner.startSession(row, p, "go", nil)
	if err != nil {
		t.Fatal(err)
	}
	return r, row
}
