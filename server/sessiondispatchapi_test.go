package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// CreateChildSession mirrors the query: the parent must be in the
// project, the depth is the parent's plus one, and the link is stored.
func (m *memConvDB) CreateChildSession(_ context.Context, a sqlc.CreateChildSessionParams) (sqlc.CreateChildSessionRow, error) {
	m.runOnCreate()
	m.mu.Lock()
	defer m.mu.Unlock()
	par, ok := m.convs[a.ParentID]
	if !ok || par.ProjectID != a.ProjectID {
		return sqlc.CreateChildSessionRow{}, pgx.ErrNoRows
	}
	c, err := m.createSessionLocked(sqlc.CreateSessionParams{
		ID: a.ID, ProjectID: a.ProjectID, CreatedBy: a.CreatedBy, Title: a.Title, HarnessKind: a.HarnessKind,
		ProviderID: a.ProviderID, ProviderName: a.ProviderName, Model: a.Model, Status: a.Status,
		SingleReply: a.SingleReply, Unattended: a.Unattended, ImageID: a.ImageID, ImageReference: a.ImageReference,
	})
	if err != nil {
		return sqlc.CreateChildSessionRow{}, err
	}
	c.ParentSessionID, c.ParentToolCallID, c.Depth = par.ID, a.ParentToolCallID, par.Depth+1
	m.convs[c.ID] = c
	// The profile is stored with the row, as the statement does (IMM-2883).
	if a.Profile != "" {
		if m.profiles == nil {
			m.profiles = map[pgtype.UUID]sqlc.SessionProfile{}
		}
		m.profiles[c.ID] = sqlc.SessionProfile{SessionID: c.ID, Profile: a.Profile, Tier: a.ProfileTier,
			AllowedTools: a.ProfileAllowedTools, SystemPrompt: a.ProfileSystemPrompt}
	}
	return sqlc.CreateChildSessionRow(c), nil
}

// dispatchAPIRig is the session rig with a parent started through the
// API whose turn stays open, so its harness can send dispatch requests.
type dispatchAPIRig struct {
	*convImages
	parent Conversation
	ps     *fakeLabSession
}

func newDispatchAPIRig(t *testing.T, extra map[string]any) *dispatchAPIRig {
	t.Helper()
	rig := &dispatchAPIRig{convImages: newConvImages(t)}
	// An unattended child is only run by a harness that says it can.
	rig.launcher.caps = &harnessv1.Capabilities{Unattended: true}
	// The parent's turn stays open; every other session answers.
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		if l := s.promptList(); len(l) > 0 && (strings.Contains(l[0], "|parent task") || strings.Contains(l[0], "|hold")) {
			return
		}
		rig.plan.answer(s, promptID)
		// A child that cleaned up says so (IMM-2656).
		s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_WorktreeReport{WorktreeReport: &harnessv1.WorktreeReport{State: "removed"}}})
	}
	b := map[string]any{"message": "parent task"}
	for k, v := range extra {
		b[k] = v
	}
	code, c, body := rig.createWith(t, b)
	if *code != http.StatusCreated {
		t.Fatalf("create parent = %d: %s", *code, body)
	}
	rig.parent = c
	waitUntil(t, "the parent's harness", func() bool { return len(rig.launcher.all()) == 1 })
	rig.ps = rig.launcher.all()[0]
	waitUntil(t, "the parent's prompt", func() bool { return len(rig.ps.promptList()) == 1 })
	return rig
}

// child is the one stored session whose parent is the rig's parent.
func (rig *dispatchAPIRig) child(t *testing.T) sqlc.Session {
	t.Helper()
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	var out []sqlc.Session
	for _, c := range rig.db.convs {
		if c.ParentSessionID.Valid && uuidString(c.ParentSessionID) == rig.parent.ID {
			out = append(out, c)
		}
	}
	if len(out) != 1 {
		t.Fatalf("%d children stored, want 1", len(out))
	}
	return out[0]
}

func (rig *dispatchAPIRig) childCount() int {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	n := 0
	for _, c := range rig.db.convs {
		if c.ParentSessionID.Valid {
			n++
		}
	}
	return n
}

// TestDispatchChildCarriesTheParentsRights: a dispatched child is a stored
// single-reply session of the parent's project, provider, model,
// author, image and unattended setting, linked to the parent and its tool
// call at the next depth, and its result is the child's reply.
// Kills: each field dropped from CreateChildSessionParams in
// dispatchChild reads back wrong here (assertion per field).
func TestDispatchChildCarriesTheParentsRights(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	rig.db.mu.Lock()
	pid := mustUUID(t, rig.parent.ID)
	par := rig.db.convs[pid]
	par.Unattended = true
	rig.db.convs[pid] = par
	rig.db.mu.Unlock()

	sendDispatch(rig.ps, "d1", "check the tests\nand the docs")
	res := rig.ps.waitResult(t, "d1")
	if res.GetError() != "" || res.GetText() != "answer 1" {
		t.Fatalf("result = %+v, want the child's reply", res)
	}
	got := rig.child(t)
	if got.ProjectID != par.ProjectID || got.ProviderID != par.ProviderID || got.Model != par.Model || got.HarnessKind != par.HarnessKind ||
		got.CreatedBy != par.CreatedBy || got.ImageID != par.ImageID || got.ImageReference != par.ImageReference || got.ProviderName != par.ProviderName {
		t.Errorf("child = %+v, want the parent's project, provider, model, author and image (%+v)", got, par)
	}
	// single_reply is set at creation and cleared once the child's result is
	// handed over (IMM-3101), which may already have happened here: see
	// TestDispatchedChildTakesMessagesOnceItsResultIsHandedOver.
	if !got.Unattended {
		t.Errorf("child unattended %v, want the parent's true", got.Unattended)
	}
	if got.Depth != 1 || got.ParentToolCallID.String != "tool-d1" || got.Title != "researcher: check the tests" {
		t.Errorf("child depth %d, tool call %q, title %q; want 1, tool-d1, researcher: check the tests", got.Depth, got.ParentToolCallID.String, got.Title)
	}
	// The child's pod carries the project's secrets and the credential of
	// the parent's provider, as the parent's does.
	s := rig.launcher.all()[1]
	if s.spec.Env["ANTHROPIC_API_KEY"] != rig.ps.spec.Env["ANTHROPIC_API_KEY"] || s.spec.Image != rig.ps.spec.Image {
		t.Errorf("child launch env/image differ from the parent's")
	}
}

// TestDispatchChildTitleFallsBackToThePrompt: with no agent type the title
// is the prompt's first line.
func TestDispatchChildTitleFallsBackToThePrompt(t *testing.T) {
	t.Parallel()
	req := &harnessv1.DispatchRequested{Prompt: "  check the tests\nand the docs"}
	if got := dispatchTitle(req); got != "check the tests" {
		t.Errorf("title = %q, want the first line", got)
	}
	req.AgentType = " reviewer "
	if got := dispatchTitle(req); got != "reviewer: check the tests" {
		t.Errorf("title = %q, want the agent type and the first line", got)
	}
}

// TestDispatchChildPermissionModeNeverWiderThanTheParents: a parent in Auto
// starts its child in Auto, audited as set by dispatch; a parent in Ask
// starts it in Ask even when the project's default is Auto.
// Kills: dropping the mode copy leaves the Auto child without a row
// (assertion); calling InheritProjectPermissionMode for the child gives the
// Ask parent's child the project default Auto (assertion).
func TestDispatchChildPermissionModeNeverWiderThanTheParents(t *testing.T) {
	t.Parallel()
	t.Run("auto parent", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchAPIRig(t, nil)
		pid := mustUUID(t, rig.parent.ID)
		rig.db.mu.Lock()
		rig.db.modes = map[pgtype.UUID]sqlc.SessionPermissionMode{pid: {SessionID: pid, Mode: PermissionModeAuto, PreviousMode: "ask"}}
		rig.db.mu.Unlock()
		sendDispatch(rig.ps, "d1", "work")
		rig.ps.waitResult(t, "d1")
		child := rig.child(t)
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		m := rig.db.modes[child.ID]
		if m.Mode != PermissionModeAuto || m.SetBy != "dispatch" {
			t.Errorf("child mode %+v, want auto set by dispatch", m)
		}
		if n := len(rig.db.modeAudits); n != 1 || !strings.Contains(rig.db.modeAudits[0].Subject, "ask -> auto") {
			t.Errorf("audits = %+v, want the child's ask -> auto", rig.db.modeAudits)
		}
	})
	t.Run("ask parent under an auto project", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchAPIRig(t, nil)
		project := mustUUID(t, rig.project)
		rig.db.mu.Lock()
		rig.db.projectModes = map[pgtype.UUID]sqlc.ProjectPermissionMode{project: {ProjectID: project, Mode: PermissionModeAuto}}
		rig.db.mu.Unlock()
		sendDispatch(rig.ps, "d1", "work")
		rig.ps.waitResult(t, "d1")
		child := rig.child(t)
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		if m, ok := rig.db.modes[child.ID]; ok {
			t.Errorf("child mode %+v, want none (Ask) under an Ask parent", m)
		}
	})
}

// TestDispatchChildImage: a request names no image and the child runs the
// parent's; one the project does not allow is refused with the reason and no
// session is stored; one it allows is used.
// Kills: ignoring req.Image runs the parent's image for the allowed one
// (assertion); skipping createImage's check stores the refused child
// (assertion on the count).
func TestDispatchChildImage(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRigImages(t)
	python, node := rig.python, rig.node
	sendDispatch(rig.ps, "d1", "work")
	if res := rig.ps.waitResult(t, "d1"); res.GetError() != "" {
		t.Fatalf("default image result = %+v", res)
	}
	if got := rig.child(t); uuidString(got.ImageID) != python {
		t.Errorf("child image %s, want the parent's %s", uuidString(got.ImageID), python)
	}

	before := rig.childCount()
	rig.ps.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchRequested{
		DispatchRequested: &harnessv1.DispatchRequested{RequestId: "d2", Prompt: "work", Image: node}}})
	res := rig.ps.waitResult(t, "d2")
	if !strings.Contains(res.GetError(), "does not allow that harness image") || rig.childCount() != before {
		t.Fatalf("not allowed image: result %+v, children %d to %d; want a refusal and no row", res, before, rig.childCount())
	}

	rig.allow(t, node)
	rig.ps.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchRequested{
		DispatchRequested: &harnessv1.DispatchRequested{RequestId: "d3", Prompt: "work", Image: node}}})
	if res := rig.ps.waitResult(t, "d3"); res.GetError() != "" {
		t.Fatalf("allowed image result = %+v", res)
	}
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	found := false
	for _, c := range rig.db.convs {
		if c.ParentSessionID.Valid && uuidString(c.ImageID) == node {
			found = true
		}
	}
	if !found {
		t.Errorf("no child runs the allowed image %s", node)
	}
}

type dispatchAPIImages struct {
	*dispatchAPIRig
	python, node string
}

func newDispatchAPIRigImages(t *testing.T) *dispatchAPIImages {
	t.Helper()
	// The images are seeded before the parent starts, in the rig's image
	// store, so the parent can be created on python.
	rig := &dispatchAPIRig{convImages: newConvImages(t)}
	python, node := rig.img.seedImage(t, "python"), rig.img.seedImage(t, "node")
	rig.allow(t, python)
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		if l := s.promptList(); len(l) > 0 && strings.Contains(l[0], "|parent task") {
			return
		}
		rig.plan.answer(s, promptID)
	}
	code, c, body := rig.createWith(t, map[string]any{"message": "parent task", "image_id": python})
	if *code != http.StatusCreated {
		t.Fatalf("create parent = %d: %s", *code, body)
	}
	rig.parent = c
	waitUntil(t, "the parent's harness", func() bool { return len(rig.launcher.all()) == 1 })
	rig.ps = rig.launcher.all()[0]
	waitUntil(t, "the parent's prompt", func() bool { return len(rig.ps.promptList()) == 1 })
	return &dispatchAPIImages{dispatchAPIRig: rig, python: python, node: node}
}

// TestDispatchRefusedWhenTheParentsModelIsNoLongerAllowed: the child is
// built by the checks a create makes, so a parent whose model the provider
// no longer allows cannot start one, and nothing is stored.
// Kills: building the plan without the provider's check (reusing the
// parent's env) starts the child anyway (assertion).
func TestDispatchRefusedWhenTheParentsModelIsNoLongerAllowed(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	pid := mustUUID(t, rig.parent.ID)
	rig.db.mu.Lock()
	par := rig.db.convs[pid]
	par.Model = "claude-retired"
	rig.db.convs[pid] = par
	rig.db.mu.Unlock()
	sendDispatch(rig.ps, "d1", "work")
	res := rig.ps.waitResult(t, "d1")
	if !strings.Contains(res.GetError(), "could not be started") || rig.childCount() != 0 {
		t.Fatalf("result %+v, children %d; want a refusal and no row", res, rig.childCount())
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Errorf("%d harnesses launched, want only the parent's", n)
	}
}

// TestDispatchChildRowsAreCountedAsSubSessions: the detail of a session
// reports how many sessions are below it, to any depth, so the delete
// confirmation can name them (IMM-2653).
// Kills: reading 0 (dropping the count) fails the equality (assertion).
func TestDispatchDetailCountsSubSessions(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	if got := subSessions(t, rig.get(t, rig.parent.ID)); got != 0 {
		t.Fatalf("sub_sessions of a session with none = %d, want 0", got)
	}
	sendDispatch(rig.ps, "d1", "work")
	rig.ps.waitResult(t, "d1")
	sendDispatch(rig.ps, "d2", "more work")
	rig.ps.waitResult(t, "d2")
	// A grandchild, stored under the first child.
	child := rig.child2(t)
	rig.db.mu.Lock()
	gid, _ := newUUID()
	rig.db.convs[gid] = sqlc.Session{ID: gid, ProjectID: child.ProjectID, ParentSessionID: child.ID, Depth: 2, Status: SessionStopped, Model: "claude-test"}
	rig.db.mu.Unlock()
	if got := subSessions(t, rig.get(t, rig.parent.ID)); got != 3 {
		t.Errorf("sub_sessions = %d, want 3 (two children and a grandchild)", got)
	}
	// A child's own detail counts only what is below it.
	if got := subSessions(t, rig.get(t, uuidString(child.ID))); got != 1 {
		t.Errorf("a child's sub_sessions = %d, want 1", got)
	}
}

// child2 is any one stored child of the rig's parent.
func (rig *dispatchAPIRig) child2(t *testing.T) sqlc.Session {
	t.Helper()
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	for _, c := range rig.db.convs {
		if c.ParentSessionID.Valid && uuidString(c.ParentSessionID) == rig.parent.ID {
			return c
		}
	}
	t.Fatal("no child stored")
	return sqlc.Session{}
}

// subSessions is the detail's sub_sessions, failing when it is absent.
func subSessions(t *testing.T, out ConversationOutput) int64 {
	t.Helper()
	if out.Body.Conversation.SubSessions == nil {
		t.Fatal("the session read has no sub_sessions")
	}
	return *out.Body.Conversation.SubSessions
}

// TestDispatchedChildrenEachGetTheirOwnWorktreeId: a dispatched child's
// harness is told its own session id as the name of its git worktree
// (IMM-2656), so two concurrent children get two worktrees, and the root
// session gets none (it works in the workspace itself).
// Kills: dropping the env line in launchSession leaves the child's
// HUDDLE_WORKTREE_ID empty (assertion); setting it for every session
// gives the root one (assertion); using the parent's id gives both children
// the same worktree (assertion).
func TestDispatchedChildrenEachGetTheirOwnWorktreeId(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	sendDispatch(rig.ps, "d1", "one")
	sendDispatch(rig.ps, "d2", "two")
	rig.ps.waitResult(t, "d1")
	rig.ps.waitResult(t, "d2")
	if got := rig.ps.spec.Env[WorktreeIDEnv]; got != "" {
		t.Errorf("the root's %s = %q, want none", WorktreeIDEnv, got)
	}
	all := rig.launcher.all()
	if len(all) != 3 {
		t.Fatalf("%d harnesses launched, want the root and two children", len(all))
	}
	seen := map[string]bool{}
	for _, s := range all[1:] {
		id := s.spec.Env[WorktreeIDEnv]
		if id == "" || id != s.spec.Env[SessionIDEnv] || id == rig.parent.ID {
			t.Errorf("a child's %s = %q, want its own session id (session %q)", WorktreeIDEnv, id, s.spec.Env[SessionIDEnv])
		}
		seen[id] = true
	}
	if len(seen) != 2 {
		t.Errorf("the two children share worktree ids %v, want two", seen)
	}
}

// sendDispatchChoice sends a request that names a provider and model.
func sendDispatchChoice(s *fakeLabSession, id, prompt, provider, model string) {
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchRequested{
		DispatchRequested: &harnessv1.DispatchRequested{RequestId: id, ToolCallId: "tool-" + id, Prompt: prompt, Provider: provider, Model: model}}})
}

// childrenOf is the stored sessions whose parent is id, oldest first.
func (rig *dispatchAPIRig) childrenOf(id string) []sqlc.Session {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	var out []sqlc.Session
	for _, c := range rig.db.convs {
		if c.ParentSessionID.Valid && uuidString(c.ParentSessionID) == id {
			out = append(out, c)
		}
	}
	return out
}

// TestDispatchChildModelAndProvider (IMM-2882): a request may name a model,
// a provider or both, checked as a create checks them; nothing named
// inherits the parent's.
// Kills: ignoring req.Model keeps the parent's model (assertion);
// ignoring req.Provider keeps the parent's provider (assertion); dropping
// the "model is required" guard sends the parent's model to the other
// provider (assertion on the refusal); returning the parent's choice
// always fails the inheritance-free cases (assertion).
func TestDispatchChildModelAndProvider(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	rig.db.mu.Lock()
	par := rig.db.convs[mustUUID(t, rig.parent.ID)]
	rig.db.mu.Unlock()

	// Nothing named: the parent's provider and model.
	sendDispatch(rig.ps, "d1", "work")
	if res := rig.ps.waitResult(t, "d1"); res.GetError() != "" {
		t.Fatalf("default result = %+v", res)
	}
	if got := rig.child(t); got.Model != par.Model || got.ProviderID != par.ProviderID {
		t.Errorf("inherited child = %s on %s, want %s on %s", got.Model, uuidString(got.ProviderID), par.Model, uuidString(par.ProviderID))
	}

	// An allowed model alone: the parent's provider with that model.
	sendDispatchChoice(rig.ps, "d2", "work", "", "claude-other")
	if res := rig.ps.waitResult(t, "d2"); res.GetError() != "" {
		t.Fatalf("allowed model result = %+v", res)
	}
	// An allowed provider and model.
	sendDispatchChoice(rig.ps, "d3", "work", rig.second, "claude-other")
	if res := rig.ps.waitResult(t, "d3"); res.GetError() != "" {
		t.Fatalf("allowed provider result = %+v", res)
	}
	var sawModel, sawProvider bool
	for _, c := range rig.childrenOf(rig.parent.ID) {
		switch c.ParentToolCallID.String {
		case "tool-d2":
			sawModel = c.Model == "claude-other" && c.ProviderID == par.ProviderID
		case "tool-d3":
			sawProvider = c.Model == "claude-other" && uuidString(c.ProviderID) == rig.second
		}
	}
	if !sawModel || !sawProvider {
		t.Errorf("model-only child ok %v, provider child ok %v; want both true", sawModel, sawProvider)
	}

	before := rig.childCount()
	for _, tc := range []struct{ name, provider, model, want string }{
		{"refused model", "", "claude-nope", "claude-nope"},
		{"refused provider", "no-such-provider", "claude-test", "no such provider"},
		{"provider without a model", rig.second, "", "model is required"},
	} {
		id := "r-" + strings.ReplaceAll(tc.name, " ", "-")
		sendDispatchChoice(rig.ps, id, "work", tc.provider, tc.model)
		res := rig.ps.waitResult(t, id)
		if !strings.Contains(res.GetError(), "could not be started") || !strings.Contains(res.GetError(), tc.want) {
			t.Errorf("%s: result %+v, want a refusal naming %q", tc.name, res, tc.want)
		}
	}
	if n := rig.childCount(); n != before {
		t.Errorf("refused requests stored %d children, want none", n-before)
	}
}

// TestDispatchNestedChildFollowsTheSameRule (IMM-2882): a child that
// dispatches inherits its own choice (not the root's) and may name another,
// refused the same way.
// Kills: building the grandchild from the root's choice gives claude-test
// (assertion); skipping the check for a nested request starts the refused
// grandchild (assertion).
func TestDispatchNestedChildFollowsTheSameRule(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	sendDispatchChoice(rig.ps, "d1", "hold this child", "", "claude-other")
	waitUntil(t, "the child's harness", func() bool { return len(rig.launcher.all()) == 2 })
	cs := rig.launcher.all()[1]
	waitUntil(t, "the child's prompt", func() bool { return len(cs.promptList()) == 1 })

	sendDispatch(cs, "n1", "grandchild")
	if res := cs.waitResult(t, "n1"); res.GetError() != "" {
		t.Fatalf("nested default result = %+v", res)
	}
	var childID string
	for _, c := range rig.childrenOf(rig.parent.ID) {
		childID = uuidString(c.ID)
	}
	gs := rig.childrenOf(childID)
	if len(gs) != 1 || gs[0].Model != "claude-other" || gs[0].Depth != 2 {
		t.Fatalf("grandchildren = %+v, want one at depth 2 on the child's claude-other", gs)
	}
	sendDispatchChoice(cs, "n2", "grandchild", "", "claude-nope")
	if res := cs.waitResult(t, "n2"); !strings.Contains(res.GetError(), "claude-nope") || len(rig.childrenOf(childID)) != 1 {
		t.Errorf("nested refused model: result %+v, grandchildren %d, want a refusal and no row", res, len(rig.childrenOf(childID)))
	}
}

// TestDispatchRefusesAProviderTheProjectDoesNotAllow (IMM-2882): once the
// project restricts its providers, a child naming one outside the list is
// refused by an error result and stores nothing, while the listed one still
// works; a provider id this organization does not have is refused the same
// way.
// Kills: dropping the providerListed check from checkChoice starts the
// unlisted child (assertion on the result and the count).
func TestDispatchRefusesAProviderTheProjectDoesNotAllow(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	pid := mustUUID(t, rig.project)
	rig.db.mu.Lock()
	par := rig.db.convs[mustUUID(t, rig.parent.ID)]
	proj := rig.db.projects[pid]
	proj.RestrictProviders = true
	rig.db.projects[pid] = proj
	rig.db.providers[pid] = []sqlc.ProjectProvider{{ProjectID: pid, ProviderID: par.ProviderID}}
	rig.db.mu.Unlock()

	// The listed provider (the parent's) still works.
	sendDispatchChoice(rig.ps, "ok", "work", rig.provider, "claude-other")
	if res := rig.ps.waitResult(t, "ok"); res.GetError() != "" {
		t.Fatalf("listed provider result = %+v", res)
	}
	before := rig.childCount()
	other, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ id, provider string }{
		{"unlisted", rig.second},
		{"other-org", uuidString(other)},
	} {
		sendDispatchChoice(rig.ps, tc.id, "work", tc.provider, "claude-test")
		res := rig.ps.waitResult(t, tc.id)
		if !strings.Contains(res.GetError(), "could not be started") || !strings.Contains(res.GetError(), "no such provider") {
			t.Errorf("%s: result %+v, want a refusal", tc.id, res)
		}
	}
	if n := rig.childCount(); n != before {
		t.Errorf("refused requests stored %d children, want none", n-before)
	}
}
