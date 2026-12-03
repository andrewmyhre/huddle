package server

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/state"
)

// IMM-2748: only the owner answers a prompt for a personal tool, and no
// always-allow rule is ever stored for one.

func TestIsPersonalMCPTool(t *testing.T) {
	t.Parallel()
	for tool, want := range map[string]bool{
		"mcp__my_gmail__send":  true,
		"mcp__my_x__a__b":      true,
		"mcp__my_":             true, // prefix alone fails closed
		"mcp__my_x__read":      true,
		"mcp__my__read":        false, // a server named "my" is not personal
		"mcp__my":              false,
		"mcp__my__my_x":        false, // my_ in the tool half of server "my"
		"mcp__monarch__list":   false,
		"mcp__mymail__send":    false, // not the my_ prefix
		"mcp__huddle_mail__x":  false,
		"my_gmail":             false, // not an MCP tool name
		"Bash":                 false,
		"":                     false,
		"mcp__x__my_tool_name": false, // my_ in the tool half only
	} {
		if got := isPersonalMCPTool(tool); got != want {
			t.Errorf("isPersonalMCPTool(%q) = %v, want %v", tool, got, want)
		}
	}
}

// Kills (each guard dropped, in the order of the rows): a nil request, a
// project tool and a personal one by anyone all pass (assertion); an empty
// caller passes (assertion); a token passes, and so does a token that
// started the session (assertion); a non-owner passes (assertion).
func TestRequirePersonalToolOwner(t *testing.T) {
	t.Parallel()
	row := sqlc.Session{CreatedBy: alice}
	tokenRow := sqlc.Session{CreatedBy: "token:ci"}
	personal := &state.PermissionRequest{ToolName: "mcp__my_gmail__send"}
	project := &state.PermissionRequest{ToolName: "mcp__docs__read"}
	for _, c := range []struct {
		name string
		row  sqlc.Session
		req  *state.PermissionRequest
		by   string
		ok   bool
	}{
		{"no request", row, nil, bob, true},
		{"a project tool by a participant", row, project, bob, true},
		{"a built-in tool by a participant", row, &state.PermissionRequest{ToolName: "Bash"}, bob, true},
		{"a personal tool by the owner", row, personal, alice, true},
		{"a personal tool by a participant", row, personal, bob, false},
		{"a personal tool by nobody", row, personal, "", false},
		{"a personal tool by a token", row, personal, "token:ci", false},
		{"a personal tool by the token that started the session", tokenRow, personal, "token:ci", false},
		{"a personal tool in an ownerless session by an empty caller", sqlc.Session{}, personal, "", false},
	} {
		err := requirePersonalToolOwner(c.row, c.req, c.by)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok=%v", c.name, err, c.ok)
		}
	}
}

// A request held by a child agent is found in the live tree and routed to
// the owner as a root's is, through checkPersonalAnswer itself. Kills: a
// roots-only lookup (findPermissionRequest without its recursion) answers 409
// for the child's request (assertion on the owner's result), and a lookup that
// returns nil on not-found answers nil (assertion).
func TestCheckPersonalAnswerFindsAChildAgentsRequest(t *testing.T) {
	t.Parallel()
	view := state.View{Roots: []*state.Node{{
		PermissionRequests: []state.PermissionRequest{{RequestID: "root", ToolName: "mcp__docs__read"}},
		Children: []*state.Node{{Children: []*state.Node{{
			PermissionRequests: []state.PermissionRequest{{RequestID: "child", ToolName: "mcp__my_gmail__send"}},
		}}}},
	}}}
	r := &sessionRun{session: &fakeLabSession{view: view}}
	row := sqlc.Session{CreatedBy: alice}
	if personal, err := r.checkPersonalAnswer(row, "child", alice); err != nil || !personal {
		t.Errorf("owner, child request: personal=%v err=%v, want true and nil", personal, err)
	}
	if _, err := r.checkPersonalAnswer(row, "child", bob); err == nil || !strings.Contains(err.Error(), "only the owner") {
		t.Errorf("participant, child request: err = %v, want the owner-only 403", err)
	}
	if personal, err := r.checkPersonalAnswer(row, "root", bob); err != nil || personal {
		t.Errorf("participant, root project tool: personal=%v err=%v, want false and nil", personal, err)
	}
	if _, err := r.checkPersonalAnswer(row, "gone", alice); err == nil || !strings.Contains(err.Error(), "not pending") {
		t.Errorf("unknown request: err = %v, want the 409 not pending", err)
	}
	if _, err := (&sessionRun{}).checkPersonalAnswer(row, "child", alice); err == nil {
		t.Error("no live view: err = nil, want the 409")
	}
}

// Kills: dropping the my_ guard in validateMCPToolRule makes the first loop
// and the options assertions fail (assertion).
func TestNoAlwaysAllowRuleForAPersonalTool(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"mcp__my_gmail__send", "mcp__my_x__a", "mcp__my_a_b__t__u"} {
		err := validateAlwaysAllow(tool, "")
		if err == nil || !strings.Contains(err.Error(), "personal tool always asks the owner") {
			t.Errorf("%q: err = %v, want the personal-tool refusal", tool, err)
		}
	}
	// A project tool is unchanged.
	if err := validateAlwaysAllow("mcp__monarch__list_accounts", ""); err != nil {
		t.Errorf("project tool refused: %v", err)
	}
	// No option is offered, whether or not the SDK suggested one.
	p := state.PermissionRequest{ToolName: "mcp__my_gmail__send", InputJSON: `{}`}
	if opts := alwaysAllowOptions(p, nil); len(opts) != 0 {
		t.Errorf("options = %+v, want none", opts)
	}
	p.Suggestions = []state.PermissionSuggestion{{ID: "s0", Allow: true, ToolName: p.ToolName}}
	if opts := alwaysAllowOptions(p, nil); len(opts) != 0 {
		t.Errorf("options with a suggestion = %+v, want none", opts)
	}
	if tool, _, ok := ruleFromCall(p.ToolName, `{}`, false); ok {
		t.Errorf("a rule was built for %q", tool)
	}
}

// A my_ rule stored before the gate existed is never handed to a harness.
func TestProjectRulesWireDropsPersonalTools(t *testing.T) {
	t.Parallel()
	db := newMemConvDB()
	pid, _ := newUUID()
	db.rules = map[pgtype.UUID][]sqlc.ProjectPermissionRule{pid: {
		{ToolName: "mcp__my_gmail__send"}, {ToolName: "mcp__docs__read"}, {ToolName: "Read"},
	}}
	got, err := newSessionRunner(db, zap.NewNop()).effectiveRulesWire(t.Context(), pid)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].GetToolName() != "mcp__docs__read" || got[1].GetToolName() != "Read" {
		t.Fatalf("wire rules = %v, want the two non-personal ones", got)
	}
}

// asOtherStarter makes session id one that other started, with the rig's
// user a joined participant.
func (rig *convAPIRig) asOtherStarter(t *testing.T, id, other string) {
	t.Helper()
	sid := mustUUID(t, id)
	rig.db.mu.Lock()
	c := rig.db.convs[sid]
	c.CreatedBy = other
	rig.db.convs[sid] = c
	rig.db.mu.Unlock()
	rig.db.setParticipant(sqlc.SessionParticipant{SessionID: sid, UserID: testSub, Role: ParticipantRoleMember, State: ParticipantJoined})
}

func approvalRig(t *testing.T) *convAPIRig {
	t.Helper()
	rig := newModeRig(t)
	rig.api.runner.mcp = &mcpProxy{servers: &fakeMCPServers{servers: map[string]MCPServerConfig{
		"my_gmail": {URL: "https://gmail.example/mcp", Enabled: true},
		"docs":     {URL: "https://docs.example/mcp", Enabled: true},
	}}, client: &fakeMCPClient{}}
	return rig
}

// Kills: dropping checkPersonalAnswer's call in AnswerPermission turns the
// participant's 403 into 200 (assertion); dropping the creator comparison in
// requirePersonalToolOwner turns it into 200 as well (assertion), and
// inverting it refuses the owner (assertion, the owner subtest).
func TestAnswerPersonalToolPromptEndToEnd(t *testing.T) {
	t.Parallel()
	t.Run("a participant is refused and the request stays pending", func(t *testing.T) {
		t.Parallel()
		rig := approvalRig(t)
		c := rig.create(t, "mcp mcp__my_gmail__send")
		req := rig.waitPending(t, c.ID)
		rig.asOtherStarter(t, c.ID, carol)
		if code := rig.answer(t, c.ID, req.RequestID, map[string]any{"allow": true}); code != http.StatusForbidden {
			t.Fatalf("participant answer = %d, want 403", code)
		}
		if got := pendingRequests(rig.get(t, c.ID)); len(got) != 1 || got[0].Answered {
			t.Fatalf("after the refusal: %+v, want it still pending", got)
		}
		// Not even a deny is a participant's to give.
		if code := rig.answer(t, c.ID, req.RequestID, map[string]any{"allow": false}); code != http.StatusForbidden {
			t.Fatalf("participant deny = %d, want 403", code)
		}
	})
	t.Run("the owner is accepted", func(t *testing.T) {
		t.Parallel()
		rig := approvalRig(t)
		c := rig.create(t, "mcp mcp__my_gmail__send")
		req := rig.waitPending(t, c.ID)
		if code := rig.answer(t, c.ID, req.RequestID, map[string]any{"allow": true}); code != http.StatusOK {
			t.Fatalf("owner answer = %d, want 200", code)
		}
	})
	t.Run("a project tool is unchanged for a participant", func(t *testing.T) {
		t.Parallel()
		rig := approvalRig(t)
		c := rig.create(t, "mcp mcp__docs__read")
		req := rig.waitPending(t, c.ID)
		rig.asOtherStarter(t, c.ID, carol)
		if code := rig.answer(t, c.ID, req.RequestID, map[string]any{"allow": true}); code != http.StatusOK {
			t.Fatalf("participant answer for a project tool = %d, want 200", code)
		}
	})
}

// Always allow on a personal tool: no option is on offer, and a POST naming
// the built rule is refused with nothing stored, for the owner and others.
func TestAlwaysAllowRefusedForAPersonalToolEndToEnd(t *testing.T) {
	t.Parallel()
	rig := approvalRig(t)
	c := rig.create(t, "mcp mcp__my_gmail__send")
	req := rig.waitPending(t, c.ID)
	if len(req.AlwaysAllow) != 0 {
		t.Fatalf("always_allow = %+v, want none", req.AlwaysAllow)
	}
	if res := rig.alwaysAllow(t, c.ID, req.RequestID, ""); res.Code != http.StatusUnprocessableEntity {
		t.Fatalf("owner always allow = %d: %s, want 422", res.Code, res.Body)
	}
	rig.asOtherStarter(t, c.ID, carol)
	if res := rig.alwaysAllow(t, c.ID, req.RequestID, ""); res.Code != http.StatusForbidden {
		t.Fatalf("participant always allow = %d: %s, want 403", res.Code, res.Body)
	}
	if rules := rig.rules(t); len(rules) != 0 {
		t.Fatalf("rules = %+v, want none stored", rules)
	}
	if got := pendingRequests(rig.get(t, c.ID)); len(got) != 1 || got[0].Answered {
		t.Fatalf("pending after the refusals: %+v", got)
	}
}

// An owner's allow for a personal tool reaches the harness with no suggestion
// ids, so no rule for the rest of the session can make it prompt-free; the
// same allow for a project tool keeps them. Kills: dropping the
// `d.SuggestionIds = nil` in AnswerPermission leaves the ids on the personal
// decision (assertion).
func TestPersonalToolAllowDropsSuggestionIDs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		tool string
		want []string
	}{
		{"mcp__my_gmail__send", nil},
		{"mcp__docs__read", []string{"s0"}},
	} {
		t.Run(c.tool, func(t *testing.T) {
			t.Parallel()
			var wl *watchedLauncher
			rig := newPermissionRigWith(t, nil, func(l LabLauncher) LabLauncher {
				wl = &watchedLauncher{LabLauncher: l}
				return wl
			})
			rig.api.runner.mcp = &mcpProxy{servers: &fakeMCPServers{servers: map[string]MCPServerConfig{
				"my_gmail": {URL: "https://gmail.example/mcp", Enabled: true},
				"docs":     {URL: "https://docs.example/mcp", Enabled: true},
			}}, client: &fakeMCPClient{}}
			cv := rig.create(t, "mcp "+c.tool)
			req := rig.waitPending(t, cv.ID)
			body := map[string]any{"allow": true, "suggestion_ids": []string{"s0"}}
			if code := rig.answer(t, cv.ID, req.RequestID, body); code != http.StatusOK {
				t.Fatalf("owner answer = %d, want 200", code)
			}
			ds := wl.session(0).decisionsTaken()
			if len(ds) != 1 || !slices.Equal(ds[0].GetSuggestionIds(), c.want) {
				t.Fatalf("decisions = %v, want one with suggestion ids %v", ds, c.want)
			}
		})
	}
}
