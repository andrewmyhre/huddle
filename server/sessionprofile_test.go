package server

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// IMM-2883, IMM-2892: launch profiles on a dispatch, resolved on the server.

func sendDispatchProfile(s *fakeLabSession, id, prompt, profile string) {
	sendDispatchProfileChoice(s, id, prompt, profile, "", "")
}

// sendDispatchProfileChoice is a request naming a profile and, optionally, a provider and model.
func sendDispatchProfileChoice(s *fakeLabSession, id, prompt, profile, provider, model string) {
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchRequested{
		DispatchRequested: &harnessv1.DispatchRequested{RequestId: id, ToolCallId: "tool-" + id, Prompt: prompt, Profile: profile, Provider: provider, Model: model}}})
}

// effProfile is one row of a project's effective profiles. provider "" and
// model "" leave both NULL.
func effProfile(t *testing.T, name, tier, provider, model string, tools []string, prompt string) sqlc.ListEffectiveProfilesRow {
	t.Helper()
	r := sqlc.ListEffectiveProfilesRow{ID: mustUUID(t, "00000000-0000-4000-8000-0000000000"+map[string]string{"coder": "c1", "reviewer": "c2", "gone": "c3"}[name]),
		Name: name, Tier: tier, AllowedTools: tools, SystemPrompt: prompt}
	if provider != "" {
		r.ProviderID = mustUUID(t, provider)
	}
	if model != "" {
		r.Model = pgtype.Text{String: model, Valid: true}
	}
	return r
}

func (m *memConvDB) ListEffectiveProfiles(_ context.Context, _ pgtype.UUID) ([]sqlc.ListEffectiveProfilesRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failProfile {
		return nil, errStoreDown
	}
	return m.effProfiles, nil
}

func (m *memConvDB) GetSessionProfile(_ context.Context, id pgtype.UUID) (sqlc.SessionProfile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failProfile {
		return sqlc.SessionProfile{}, errStoreDown
	}
	p, ok := m.profiles[id]
	if !ok {
		return sqlc.SessionProfile{}, pgx.ErrNoRows
	}
	return p, nil
}

// The pod limits (IMM-3094) are not recorded by this fake: no session here has any.
func (m *memConvDB) GetSessionResources(context.Context, pgtype.UUID) (sqlc.SessionResource, error) {
	return sqlc.SessionResource{}, pgx.ErrNoRows
}

func (m *memConvDB) PutSessionResources(context.Context, sqlc.PutSessionResourcesParams) error {
	return nil
}

// storedOf is the profile stored for the one child of the rig's parent.
func (rig *dispatchAPIRig) storedOf(t *testing.T, tool string) (sqlc.SessionProfile, bool) {
	t.Helper()
	for _, c := range rig.childrenOf(rig.parent.ID) {
		if c.ParentToolCallID.String == tool {
			rig.db.mu.Lock()
			defer rig.db.mu.Unlock()
			p, ok := rig.db.profiles[c.ID]
			return p, ok
		}
	}
	t.Fatalf("no child for %s", tool)
	return sqlc.SessionProfile{}, false
}

// TestDispatchUnknownOrSwitchedOffProfileIsRefused: a name the project's
// effective profiles do not hold, or hold switched off, gets an error that
// lists the names that ARE available (a switched-off one is not among them),
// and no child is stored or launched.
// Kills: dropping the SwitchedOff case launches the child (assertion on the
// result and the count); returning the unfiltered names lists the
// switched-off one (assertion); dropping the not-found case dereferences nil
// or launches under nothing (assertion); not sorting the names fails the
// order assertion.
func TestDispatchUnknownOrSwitchedOffProfileIsRefused(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	off := effProfile(t, "gone", "organization", "", "", nil, "")
	off.SwitchedOff = true
	rig.db.mu.Lock()
	rig.db.effProfiles = []sqlc.ListEffectiveProfilesRow{
		effProfile(t, "reviewer", "install", "", "", nil, ""), effProfile(t, "coder", "project", "", "", nil, ""), off}
	rig.db.mu.Unlock()

	sendDispatchProfile(rig.ps, "d1", "work", "turbo")
	res := rig.ps.waitResult(t, "d1")
	if !strings.Contains(res.GetError(), `unknown profile "turbo"`) || !strings.Contains(res.GetError(), "available profiles are coder, reviewer") || res.GetText() != "" {
		t.Errorf("unknown: result = %+v, want the refusal listing coder, reviewer", res)
	}
	sendDispatchProfile(rig.ps, "d2", "work", "gone")
	res = rig.ps.waitResult(t, "d2")
	if !strings.Contains(res.GetError(), `profile "gone" is switched off`) || strings.Contains(res.GetError(), "coder, gone") || !strings.Contains(res.GetError(), "coder, reviewer") {
		t.Errorf("switched off: result = %+v, want the switched-off refusal listing coder, reviewer only", res)
	}
	if n := rig.childCount(); n != 0 || len(rig.launcher.all()) != 1 {
		t.Errorf("%d children stored, %d harnesses launched; want none besides the parent", n, len(rig.launcher.all()))
	}
	// With nothing available at all the message says so.
	rig.db.mu.Lock()
	rig.db.effProfiles = nil
	rig.db.mu.Unlock()
	sendDispatchProfile(rig.ps, "d3", "work", "coder")
	if res := rig.ps.waitResult(t, "d3"); !strings.Contains(res.GetError(), "available profiles are none") {
		t.Errorf("no profiles: result = %+v, want 'available profiles are none'", res)
	}
}

// TestDispatchResolvesTheProfile: the server turns the name into the child's
// provider, model, tools and prompt: the child's row has the profile's
// provider and model, its harness env has the name, tools and prompt, and
// the stored record has the tier, tools and prompt as resolved.
// Kills: dropping the profile branch of dispatchChoice leaves the parent's
// model (assertion on the row); dropping ProfileToolsEnv or ProfilePromptEnv
// from the launch leaves the env key out (assertion); dropping any of the
// three Profile* fields from CreateChildSessionParams stores it empty
// (assertion per field).
func TestDispatchResolvesTheProfile(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	rig.db.mu.Lock()
	rig.db.effProfiles = []sqlc.ListEffectiveProfilesRow{
		effProfile(t, "coder", "organization", rig.second, "claude-other", []string{"Read", "Edit"}, "be lean")}
	rig.db.mu.Unlock()
	sendDispatchProfile(rig.ps, "d1", "work", " coder ")
	if res := rig.ps.waitResult(t, "d1"); res.GetError() != "" {
		t.Fatalf("result = %+v, want the child's reply", res)
	}
	child := rig.child(t)
	if child.Model != "claude-other" || uuidString(child.ProviderID) != rig.second {
		t.Errorf("child = %s on %s, want the profile's claude-other on %s", child.Model, uuidString(child.ProviderID), rig.second)
	}
	env := rig.launcher.all()[1].spec.Env
	if env[ProfileEnv] != "coder" || env[ProfileToolsEnv] != "Read,Edit" || env[ProfilePromptEnv] != "be lean" || env["HUDDLE_MODEL"] != "claude-other" {
		t.Errorf("child env profile %q tools %q prompt %q model %q", env[ProfileEnv], env[ProfileToolsEnv], env[ProfilePromptEnv], env["HUDDLE_MODEL"])
	}
	got, ok := rig.storedOf(t, "tool-d1")
	if !ok || got.Profile != "coder" || got.Tier != "organization" || strings.Join(got.AllowedTools, ",") != "Read,Edit" || got.SystemPrompt != "be lean" {
		t.Errorf("stored = %+v, want coder / organization / Read,Edit / be lean", got)
	}
}

// TestDispatchProfileLeavesNullFieldsToTheDefault: a profile with no provider
// and model, no tools and no prompt changes nothing but the profile: the
// child has the parent's model, no tools or prompt env, and NULL tools stored;
// an empty tool list is no tools and stays distinct from NULL.
// Kills: treating a NULL model as set sends an empty model (assertion on the
// row); setting ProfileToolsEnv for nil tools sets the key (assertion);
// testing len(tools) > 0 instead of != nil leaves the empty list's key unset
// (assertion).
func TestDispatchProfileLeavesNullFieldsToTheDefault(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	rig.db.mu.Lock()
	par := rig.db.convs[mustUUID(t, rig.parent.ID)]
	rig.db.effProfiles = []sqlc.ListEffectiveProfilesRow{
		effProfile(t, "coder", "install", "", "", nil, ""), effProfile(t, "reviewer", "project", "", "", []string{}, "")}
	rig.db.mu.Unlock()
	sendDispatchProfile(rig.ps, "d1", "work", "coder")
	sendDispatchProfile(rig.ps, "d2", "work", "reviewer")
	for _, id := range []string{"d1", "d2"} {
		if res := rig.ps.waitResult(t, id); res.GetError() != "" {
			t.Fatalf("%s result = %+v", id, res)
		}
	}
	for _, c := range rig.childrenOf(rig.parent.ID) {
		if c.Model != par.Model || c.ProviderID != par.ProviderID {
			t.Errorf("child %s = %s, want the parent's %s", c.ParentToolCallID.String, c.Model, par.Model)
		}
	}
	for _, s := range rig.launcher.all()[1:] {
		switch s.spec.Env[ProfileEnv] {
		case "coder":
			if _, ok := s.spec.Env[ProfileToolsEnv]; ok {
				t.Errorf("nil tools set %s", ProfileToolsEnv)
			}
			if _, ok := s.spec.Env[ProfilePromptEnv]; ok {
				t.Errorf("an empty prompt set %s", ProfilePromptEnv)
			}
		case "reviewer":
			if v, ok := s.spec.Env[ProfileToolsEnv]; !ok || v != "" {
				t.Errorf("an empty tool list: %s = %q, set %v; want set and empty", ProfileToolsEnv, v, ok)
			}
		default:
			t.Errorf("a child with profile %q", s.spec.Env[ProfileEnv])
		}
	}
	if got, _ := rig.storedOf(t, "tool-d1"); got.AllowedTools != nil {
		t.Errorf("NULL tools stored as %#v", got.AllowedTools)
	}
	if got, _ := rig.storedOf(t, "tool-d2"); got.AllowedTools == nil || len(got.AllowedTools) != 0 {
		t.Errorf("empty tools stored as %#v, want a non-nil empty list", got.AllowedTools)
	}
}

// TestDispatchExplicitChoiceOverridesTheProfile: the request's own model and
// provider win over the profile's (the IMM-2882 rule), a model alone keeps
// the profile's provider, and an explicit model the project does not allow is
// refused.
// Kills: ignoring the request's model when a profile is set runs the
// profile's (assertion on the row); sending the parent's provider with a
// model-only override instead of the profile's (assertion on the provider);
// dropping the explicit provider case runs the profile's provider
// (assertion); skipping createPlan for an explicit choice starts the refused
// child (assertion).
func TestDispatchExplicitChoiceOverridesTheProfile(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	rig.db.mu.Lock()
	par := rig.db.convs[mustUUID(t, rig.parent.ID)]
	rig.db.effProfiles = []sqlc.ListEffectiveProfilesRow{effProfile(t, "coder", "install", rig.second, "claude-test", nil, "")}
	rig.db.mu.Unlock()
	sendDispatchProfileChoice(rig.ps, "d1", "work", "coder", "", "claude-other")
	sendDispatchProfileChoice(rig.ps, "d2", "work", "coder", uuidString(par.ProviderID), "claude-other")
	for _, id := range []string{"d1", "d2"} {
		if res := rig.ps.waitResult(t, id); res.GetError() != "" {
			t.Fatalf("%s result = %+v", id, res)
		}
	}
	for _, c := range rig.childrenOf(rig.parent.ID) {
		switch c.ParentToolCallID.String {
		case "tool-d1":
			if c.Model != "claude-other" || uuidString(c.ProviderID) != rig.second {
				t.Errorf("model-only override = %s on %s, want claude-other on the profile's %s", c.Model, uuidString(c.ProviderID), rig.second)
			}
		case "tool-d2":
			if c.Model != "claude-other" || c.ProviderID != par.ProviderID {
				t.Errorf("provider+model override = %s on %s, want claude-other on the named %s", c.Model, uuidString(c.ProviderID), uuidString(par.ProviderID))
			}
		}
	}
	before := rig.childCount()
	sendDispatchProfileChoice(rig.ps, "d3", "work", "coder", "", "claude-nope")
	if res := rig.ps.waitResult(t, "d3"); !strings.Contains(res.GetError(), "claude-nope") || rig.childCount() != before {
		t.Errorf("refused override: result %+v, children %d (was %d), want a refusal and no child", res, rig.childCount(), before)
	}
}

// TestDispatchRefusesAProfileModelTheProjectDoesNotAllow: a profile resolved
// from a wider tier can name a model this project does not allow (the API
// checked it against the provider only), so the dispatch re-checks and the
// refusal names the profile and its tier. A profile whose provider was
// deleted is refused the same way, not run on another provider.
// Kills: dropping the profile prefix in sessionChoice.explain gives a refusal
// that does not name the profile (assertion); dropping profile/profileTier
// from the choice does the same; skipping the model check for a profile
// choice starts the child (assertion on the count); dropping the
// ProviderID.Valid guard sends an empty provider (assertion on the message).
func TestDispatchRefusesAProfileModelTheProjectDoesNotAllow(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	rig.db.mu.Lock()
	rig.db.effProfiles = []sqlc.ListEffectiveProfilesRow{
		effProfile(t, "coder", "organization", rig.second, "claude-nope", nil, ""),
		effProfile(t, "reviewer", "install", "", "claude-test", nil, "")}
	rig.db.mu.Unlock()
	sendDispatchProfile(rig.ps, "d1", "work", "coder")
	res := rig.ps.waitResult(t, "d1")
	for _, want := range []string{"could not be started", `profile "coder" (organization tier)`, "claude-nope"} {
		if !strings.Contains(res.GetError(), want) {
			t.Errorf("result %+v, want a refusal containing %q", res, want)
		}
	}
	sendDispatchProfile(rig.ps, "d2", "work", "reviewer")
	if res := rig.ps.waitResult(t, "d2"); !strings.Contains(res.GetError(), "provider has been deleted") || !strings.Contains(res.GetError(), `profile "reviewer"`) {
		t.Errorf("deleted provider: result %+v, want the deleted-provider refusal naming the profile", res)
	}
	if n := rig.childCount(); n != 0 {
		t.Errorf("%d children stored after two refusals, want none", n)
	}
}

// TestDispatchProfileReadErrorRefuses: a failure reading the project's
// profiles refuses the dispatch (a child must not start with the profile
// silently dropped).
// Kills: ignoring the ListEffectiveProfiles error launches a default child
// (assertion).
func TestDispatchProfileReadErrorRefuses(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	rig.db.mu.Lock()
	rig.db.failProfile = true
	rig.db.mu.Unlock()
	sendDispatchProfile(rig.ps, "d1", "work", "coder")
	if res := rig.ps.waitResult(t, "d1"); !strings.Contains(res.GetError(), "read the project's profiles") || rig.childCount() != 0 {
		t.Errorf("result %+v, children %d; want the read refusal and no child", res, rig.childCount())
	}
}

// TestDispatchRefusedFromACoderSession: a session launched under a profile
// is offered no dispatch tool, so its request is a harness that broke the
// rule: refused, nothing launched.
// Kills: dropping the r.spec.Env[ProfileEnv] check launches a child
// (assertion).
func TestDispatchRefusedFromACoderSession(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	p := labPlan{cfg: LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env: map[string]string{"ANTHROPIC_API_KEY": convSecret}, secret: []byte(convSecret),
		harness: LabHarness{Image: "registry.invalid/harness:1"}, profile: launchProfile{Name: "coder"}}
	parent, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1}, p, "task", nil)
	if err != nil {
		t.Fatal(err)
	}
	rig.scriptFor(parent.idStr, rig.hang())
	rig.hello(t, parent)
	ps := rig.sessionOf(t, parent)
	sendDispatch(ps, "d1", "work")
	res := rig.refusedWithout(t, ps, "d1", 0)
	if res == nil || !strings.Contains(res.GetError(), "coder sub-agent cannot start sub-agents") {
		t.Fatalf("result = %+v, want the refusal", res)
	}
}

// TestLaunchCarriesTheProfileAndNoMCP: a launch under a profile sets
// ProfileEnv, the tool and prompt env and lists no MCP server, though the plan
// has some; a launch without one sets none of them and keeps its servers.
// Kills: dropping `env[ProfileEnv] = p.profile.Name` (assertion on the env);
// dropping `&& !p.profile.set()` from the MCP block leaves MCPServersEnv set
// (assertion); dropping the tools or prompt env leaves the key unset
// (assertion).
func TestLaunchCarriesTheProfileAndNoMCP(t *testing.T) {
	rig := newMCPRig(t)
	run := func(profile launchProfile) *fakeLabSession {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		p := labPlan{
			cfg:        LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
			env:        map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
			secret:     []byte(convSecret),
			harness:    LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
			mcpServers: []string{"monarch"},
			profile:    profile,
		}
		r, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1}, p, "go", nil)
		if err != nil {
			t.Fatal(err)
		}
		rig.hello(t, r)
		return rig.sessionOf(t, r)
	}
	coder := run(launchProfile{Name: "coder", AllowedTools: []string{"Read", "Bash"}, SystemPrompt: "lean"})
	if e := coder.spec.Env; e[ProfileEnv] != "coder" || e[ProfileToolsEnv] != "Read,Bash" || e[ProfilePromptEnv] != "lean" {
		t.Errorf("profile env = %q / %q / %q, want coder / Read,Bash / lean", e[ProfileEnv], e[ProfileToolsEnv], e[ProfilePromptEnv])
	}
	if v, ok := coder.spec.Env[MCPServersEnv]; ok {
		t.Errorf("a profile launch was given %s = %q", MCPServersEnv, v)
	}
	plain := run(launchProfile{})
	for _, k := range []string{ProfileEnv, ProfileToolsEnv, ProfilePromptEnv} {
		if v, ok := plain.spec.Env[k]; ok {
			t.Errorf("a default launch was given %s = %q", k, v)
		}
	}
	if got := plain.spec.Env[MCPServersEnv]; got != "monarch" {
		t.Errorf("a default launch has %s = %q, want monarch", MCPServersEnv, got)
	}
}

// resumeInterruptedChild relaunches an interrupted single-reply session whose
// stored profile is stored (nil stores none), and returns the relaunched harness.
func resumeInterruptedChild(t *testing.T, stored *sqlc.SessionProfile, failProfile bool, eff []sqlc.ListEffectiveProfilesRow) (*fakeLabSession, resumeOutcome, int) {
	t.Helper()
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "left queued")
	launches := len(rig.launcher.all())
	rig.db.mu.Lock()
	row := rig.db.convs[id]
	row.SingleReply, row.Status = true, SessionInterrupted
	rig.db.convs[id] = row
	if stored != nil {
		st := *stored
		st.SessionID = id
		rig.db.profiles = map[pgtype.UUID]sqlc.SessionProfile{id: st}
	}
	rig.db.effProfiles = eff
	rig.db.failProfile = failProfile
	rig.db.mu.Unlock()
	got := rig.api.resumeQueued(cid)
	if got == resumeSettled {
		waitUntil(t, "relaunched", func() bool { return len(rig.launcher.all()) == launches+1 })
		return rig.launcher.all()[launches], got, launches
	}
	return nil, got, launches
}

// TestResumedChildReappliesWhatWasDispatched: an interrupted profiled child
// relaunches with the name, tools and prompt STORED at its dispatch, not
// what the profile says now (the project edited the profile, or deleted it,
// in between), with no MCP server names; a child without a profile does not
// gain one.
// Kills: dropping `p.profile, err = a.storedProfile` in resume relaunches
// with no HUDDLE_PROFILE (assertion); resolving the name again on resume
// (the effective profiles hold a different prompt and tools) sends the new
// values (assertion); dropping the tools or prompt from storedProfile's
// return leaves the keys unset (assertion).
func TestResumedChildReappliesWhatWasDispatched(t *testing.T) {
	t.Parallel()
	stored := &sqlc.SessionProfile{Profile: "coder", Tier: "organization", AllowedTools: []string{"Read"}, SystemPrompt: "as dispatched"}
	changed := []sqlc.ListEffectiveProfilesRow{effProfile(t, "coder", "project", "", "", []string{"Bash"}, "edited since")}
	s, _, _ := resumeInterruptedChild(t, stored, false, changed)
	if e := s.spec.Env; e[ProfileEnv] != "coder" || e[ProfileToolsEnv] != "Read" || e[ProfilePromptEnv] != "as dispatched" {
		t.Errorf("relaunched profile env = %q / %q / %q, want coder / Read / as dispatched", e[ProfileEnv], e[ProfileToolsEnv], e[ProfilePromptEnv])
	}
	if v, ok := s.spec.Env[MCPServersEnv]; ok {
		t.Errorf("a relaunched profiled child was given %s = %q", MCPServersEnv, v)
	}
	// The profile deleted since: the stored values still apply.
	gone, _, _ := resumeInterruptedChild(t, stored, false, nil)
	if gone.spec.Env[ProfilePromptEnv] != "as dispatched" {
		t.Errorf("with the profile deleted, relaunched prompt = %q, want the stored one", gone.spec.Env[ProfilePromptEnv])
	}
	plain, _, _ := resumeInterruptedChild(t, nil, false, changed)
	if v, ok := plain.spec.Env[ProfileEnv]; ok {
		t.Errorf("a child with no profile was given %s = %q on resume", ProfileEnv, v)
	}
}

// TestResumeRefusedWhenTheProfileIsUnreadable: a resume that cannot read the
// stored profile launches nothing rather than a wider child.
// Kills: treating the read error as "no profile" relaunches (assertion on
// the launch count).
func TestResumeRefusedWhenTheProfileIsUnreadable(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	_, id := rig.queueOn(t, "left queued")
	rig.db.mu.Lock()
	row := rig.db.convs[id]
	row.SingleReply, row.Status = true, SessionInterrupted
	rig.db.convs[id] = row
	rig.db.failProfile = true
	rig.db.mu.Unlock()
	if _, _, err := rig.api.resume(t.Context(), rig.storedRow(uuidString(id)), "again", alice, nil, nil, false, keyedSend{}); err == nil {
		t.Error("the resume went through, want a refusal")
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Errorf("%d harnesses launched in all, want only the first", n)
	}
}
