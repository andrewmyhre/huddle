package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/state"
)

// Always allow (IMM-2417): the project's rules, end to end through the
// real hub and the fake harness, and the rule gate on its own.

func (rig *convAPIRig) alwaysAllow(t *testing.T, id, requestID, suggestion string) *httpResult {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"suggestion_id": suggestion})
	path := strings.Replace(convPath(ConversationAlwaysAllowPath, rig.project, id), "{requestID}", requestID, 1)
	rec := rig.do(t, http.MethodPost, path, string(b))
	return &httpResult{Code: rec.Code, Body: rec.Body.String()}
}

type httpResult struct {
	Code int
	Body string
}

func (rig *convAPIRig) rules(t *testing.T) []ProjectPermissionRule {
	t.Helper()
	rec := rig.do(t, http.MethodGet, convPath(ProjectPermissionRulesPath, rig.project, ""), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list rules = %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		Rules []ProjectPermissionRule `json:"rules"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Rules
}

func (rig *convAPIRig) deleteRule(t *testing.T, id string) int {
	t.Helper()
	code, _ := rig.deleteRuleBody(t, id)
	return code
}

// deleteRuleBody is the delete's status and the sessions it stopped.
func (rig *convAPIRig) deleteRuleBody(t *testing.T, id string) (int, []string) {
	t.Helper()
	path := strings.Replace(convPath(ProjectPermissionRulePath, rig.project, ""), "{ruleID}", id, 1)
	rec := rig.do(t, http.MethodDelete, path, "")
	var out struct {
		Stopped  []string `json:"stopped_conversations"`
		Sessions []string `json:"stopped_sessions"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	// IMM-2662: stopped_sessions is the same list under its session name.
	if rec.Code == http.StatusOK && (out.Sessions == nil || !reflect.DeepEqual(out.Sessions, out.Stopped)) {
		t.Errorf("stopped_sessions = %v, want %v (stopped_sessions)", out.Sessions, out.Stopped)
	}
	return rec.Code, out.Stopped
}

// settle waits until the session has n completed turns or holds a
// permission request, whichever comes first, and reports both. A test that
// expects a call to run, or to be held, asserts on what it returns, so a
// wrong outcome fails as an assertion and not as a wait running out.
func (rig *convAPIRig) settle(t *testing.T, id string, n int) (int, []LabPermissionRequest) {
	t.Helper()
	var done int
	var held []LabPermissionRequest
	waitUntil(t, "turns completed or a request held", func() bool {
		out := rig.get(t, id)
		done = 0
		for _, m := range out.Body.Messages {
			if m.CompletedAt != nil {
				done++
			}
		}
		held = pendingRequests(out)
		return len(held) > 0 || (done >= n && out.Body.Conversation.Status == SessionIdle)
	})
	return done, held
}

// settleRan waits until the session has n completed turns and is idle,
// and reports the turns done and the requests still held. It is for a call a
// rule covers: the harness sends such a call's PermissionRequested and its
// PermissionResolved (answered by RULE) as two events, so the request is
// listed as pending for a moment even though nothing waits on a person
// (IMM-2448), and settle would return on that moment. A call that really is
// held never completes the turn, so it fails here as an assertion on the
// state after the wait, with the held request in the message (IMM-2448).
func (rig *convAPIRig) settleRan(t *testing.T, id string, n int) (int, []LabPermissionRequest) {
	t.Helper()
	deadline := time.Now().Add(loadFactor * 5 * time.Second)
	for {
		out := rig.get(t, id)
		done := 0
		for _, m := range out.Body.Messages {
			if m.CompletedAt != nil {
				done++
			}
		}
		held := pendingRequests(out)
		if done >= n && out.Body.Conversation.Status == SessionIdle {
			return done, held
		}
		if time.Now().After(deadline) {
			t.Fatalf("after 5s: %d turns done, want %d, held %+v, want the rule-covered call to have run", done, n, held)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ruleAnswers are the stored permission_resolved events' answered_by/rule
// pairs, in order.
func (rig *convAPIRig) ruleAnswers(id string) []string {
	var out []string
	for _, e := range rig.db.storedEvents(id) {
		if e.Kind != "permission_resolved" {
			continue
		}
		var ev struct {
			AgentEvent struct {
				PermissionResolved struct {
					AnsweredBy string `json:"answered_by"`
					Rule       string `json:"rule"`
				} `json:"permission_resolved"`
			} `json:"agent_event"`
		}
		if json.Unmarshal(e.Event, &ev) == nil {
			r := ev.AgentEvent.PermissionResolved
			out = append(out, r.AnsweredBy+"/"+r.Rule)
		}
	}
	return out
}

// TestAlwaysAllowStoresAProjectRule: Always allow on a prompt stores a rule
// for the project and allows the call; a later matching call in another
// session of the project runs without a prompt and is recorded as
// answered by RULE with the rule's text; a call the rule does not name is
// still asked about.
func TestAlwaysAllowStoresAProjectRule(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	a := rig.create(t, "run npm test")
	req := rig.waitPending(t, a.ID)
	if len(req.AlwaysAllow) != 2 || req.AlwaysAllow[0].SuggestionID != "s0" || req.AlwaysAllow[0].Rule != "Bash(npm test)" || req.AlwaysAllow[1].Rule != "Bash" {
		t.Fatalf("always_allow options = %+v, want the suggestion Bash(npm test)", req.AlwaysAllow)
	}
	res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0")
	if res.Code != http.StatusOK {
		t.Fatalf("always allow = %d: %s", res.Code, res.Body)
	}
	rig.waitTurns(t, a.ID, 1)
	waitUntil(t, "the allowed call's reply", func() bool { return rig.lastMessage(a.ID) != "" })
	if got := rig.lastMessage(a.ID); got != "ran npm test" {
		t.Fatalf("reply = %q, want the call to have run", got)
	}
	rules := rig.rules(t)
	if len(rules) != 1 || rules[0].Rule != "Bash(npm test)" || rules[0].ToolName != "Bash" || rules[0].RuleContent != "npm test" || rules[0].CreatedBy == "" {
		t.Fatalf("rules = %+v, want one Bash(npm test)", rules)
	}

	// Another session of the project: no prompt, answered by RULE.
	b := rig.create(t, "run npm test")
	if done, held := rig.settleRan(t, b.ID, 1); len(held) != 0 || done != 1 {
		t.Fatalf("a rule-covered call: %d turns done, held %+v, want it to run", done, held)
	}
	waitUntil(t, "the rule answer stored", func() bool { return len(rig.ruleAnswers(b.ID)) == 1 })
	if got := rig.ruleAnswers(b.ID)[0]; got != "PERMISSION_ANSWERER_RULE/Bash(npm test)" {
		t.Fatalf("stored answer = %q, want RULE with the rule text", got)
	}
	// Stored events are written by the writer, behind the live view.
	waitUntil(t, "the rule-covered call's reply", func() bool { return rig.lastMessage(b.ID) != "" })
	if got := rig.lastMessage(b.ID); got != "ran npm test" {
		t.Fatalf("reply = %q", got)
	}

	// Not covered: asked.
	c := rig.create(t, "run npm install")
	rig.waitPending(t, c.ID)
}

// TestAlwaysAllowReachesRunningSessionsAndDeletionStopsAtOnce: a rule
// added in one session applies to a session of the project that is
// already running, and deleting it makes the next matching call there be
// asked about again, with no relaunch.
func TestAlwaysAllowReachesRunningSessionsAndDeletionStopsAtOnce(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	a := rig.create(t, "run echo hi")
	reqA := rig.waitPending(t, a.ID)
	// b is running (its first turn is held), and will see the rule mid-session.
	b := rig.create(t, "run echo hi")
	reqB := rig.waitPending(t, b.ID)
	if code := rig.answer(t, b.ID, reqB.RequestID, map[string]any{"allow": true}); code != http.StatusOK {
		t.Fatalf("allow b = %d", code)
	}
	rig.waitTurns(t, b.ID, 1)

	if res := rig.alwaysAllow(t, a.ID, reqA.RequestID, "s0"); res.Code != http.StatusOK {
		t.Fatalf("always allow = %d: %s", res.Code, res.Body)
	}
	rig.waitTurns(t, a.ID, 1)
	rules := rig.rules(t)
	if len(rules) != 1 {
		t.Fatalf("rules = %+v", rules)
	}

	// b was already running: its next matching call is not held.
	if rec := rig.send(t, b.ID, "run echo hi"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d", rec.Code)
	}
	if done, held := rig.settleRan(t, b.ID, 2); len(held) != 0 || done != 2 {
		t.Fatalf("running session: %d turns done, held %+v, want the rule-covered call to run", done, held)
	}

	// Delete: the very next call is held again.
	if code := rig.deleteRule(t, rules[0].ID); code != http.StatusOK {
		t.Fatalf("delete = %d, want 200", code)
	}
	if rec := rig.send(t, b.ID, "run echo hi"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d", rec.Code)
	}
	if done, held := rig.settle(t, b.ID, 3); len(held) != 1 || done != 2 {
		t.Fatalf("after the delete: %d turns done, held %+v, want the call held again", done, held)
	}
	if got := rig.rules(t); len(got) != 0 {
		t.Fatalf("rules after delete = %+v", got)
	}
	// A rule that is gone is 404, not 204 again.
	if code := rig.deleteRule(t, rules[0].ID); code != http.StatusNotFound {
		t.Fatalf("second delete = %d, want 404", code)
	}
}

// TestAlwaysAllowRelaunchGetsTheRules: a session launched after the rule
// was stored has it before its first call.
func TestAlwaysAllowRelaunchGetsTheRules(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	a := rig.create(t, "run ls -la")
	req := rig.waitPending(t, a.ID)
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusOK {
		t.Fatalf("always allow = %d: %s", res.Code, res.Body)
	}
	rig.waitTurns(t, a.ID, 1)
	b := rig.create(t, "run ls -la")
	if done, held := rig.settleRan(t, b.ID, 1); len(held) != 0 || done != 1 {
		t.Fatalf("a new session: %d turns done, held %+v, want the rule-covered call to run", done, held)
	}
}

// TestAlwaysAllowRuleCoveredCallIsPendingBeforeItsResolution pins IMM-2448:
// the harness lists a rule-covered call's request before it resolves it, so a
// reader sees it pending for a moment. With the gap held open for 400ms the
// request is seen pending (answered by nobody yet), settle returns on it, and
// settleRan waits past it to the turn's end with the call answered by RULE.
// Without settleRan the relaunch tests failed 2 in 20 under -race.
func TestAlwaysAllowRuleCoveredCallIsPendingBeforeItsResolution(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, map[string]string{"FAKE_RULE_RESOLVE_DELAY": "400ms"})
	a := rig.create(t, "run ls -la")
	req := rig.waitPending(t, a.ID)
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusOK {
		t.Fatalf("always allow = %d: %s", res.Code, res.Body)
	}
	rig.waitTurns(t, a.ID, 1)

	b := rig.create(t, "run ls -la")
	// The gap is real: the request is listed pending for a while.
	if _, held := rig.settle(t, b.ID, 1); len(held) != 1 {
		t.Fatalf("settle returned held %+v, want the request seen pending inside the 400ms gap", held)
	}
	done, held := rig.settleRan(t, b.ID, 1)
	if done != 1 || len(held) != 0 {
		t.Fatalf("%d turns done, held %+v, want the call to have run", done, held)
	}
	waitUntil(t, "the rule answer stored", func() bool { return len(rig.ruleAnswers(b.ID)) == 1 })
	if got := rig.ruleAnswers(b.ID)[0]; got != "PERMISSION_ANSWERER_RULE/Bash(ls -la)" {
		t.Fatalf("stored answer = %q, want RULE with the rule text", got)
	}
}

// TestAlwaysAllowRoles: the add route needs PermissionRules: Create, the
// list Read and the delete Delete; no project token role holds any.
func TestAlwaysAllowRoles(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	a := rig.create(t, "run uname -a")
	req := rig.waitPending(t, a.ID)

	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesRead, rulesDelete))
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusForbidden {
		t.Fatalf("always allow without Create = %d, want 403", res.Code)
	}
	if got := rig.rules(t); len(got) != 0 {
		t.Fatalf("a refused request stored a rule: %+v", got)
	}
	path := strings.Replace(convPath(ConversationAlwaysAllowPath, rig.project, a.ID), "{requestID}", req.RequestID, 1)
	for i, role := range []string{db.AgentClientRole, db.ProjectAgentClientRole} {
		auth := "Bearer " + rig.mintRole(t, rig.project, fmt.Sprintf("tok-%d", i), role)
		if rec := rig.doBearer(t, auth, false, http.MethodPost, path, `{"suggestion_id":"s0"}`); rec.Code != http.StatusForbidden {
			t.Fatalf("always allow with a %s token = %d, want 403", role, rec.Code)
		}
		if rec := rig.doBearer(t, auth, false, http.MethodGet, convPath(ProjectPermissionRulesPath, rig.project, ""), ""); rec.Code != http.StatusForbidden {
			t.Fatalf("list with a %s token = %d, want 403", role, rec.Code)
		}
	}

	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesCreate))
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusOK {
		t.Fatalf("always allow with Create = %d: %s", res.Code, res.Body)
	}
	if rec := rig.do(t, http.MethodGet, convPath(ProjectPermissionRulesPath, rig.project, ""), ""); rec.Code != http.StatusForbidden {
		t.Fatalf("list without Read = %d, want 403", rec.Code)
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesCreate, rulesRead))
	rules := rig.rules(t)
	if len(rules) != 1 {
		t.Fatalf("rules = %+v", rules)
	}
	if code := rig.deleteRule(t, rules[0].ID); code != http.StatusForbidden {
		t.Fatalf("delete without Delete = %d, want 403", code)
	}
	if got := rig.rules(t); len(got) != 1 {
		t.Fatalf("a refused delete removed the rule: %+v", got)
	}
}

// TestAlwaysAllowOffersAWholeToolRuleForAWriteTool (IMM-2904, owner decision
// 2026-11-30): a Write call's whole-tool rule is accepted, with the SDK's
// suggestion first and the "every call" option the one built beside it.
func TestAlwaysAllowOffersAWholeToolRuleForAWriteTool(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	w := rig.create(t, "write notes.txt")
	req := rig.waitPending(t, w.ID)
	if len(req.AlwaysAllow) != 1 || req.AlwaysAllow[0].SuggestionID != "s0" || req.AlwaysAllow[0].Rule != "Write" {
		t.Fatalf("a Write call lists always_allow %+v, want one whole-tool Write (the suggestion, not listed twice)", req.AlwaysAllow)
	}
	if res := rig.alwaysAllow(t, w.ID, req.RequestID, "s0"); res.Code != http.StatusOK {
		t.Fatalf("always allow Write = %d: %s", res.Code, res.Body)
	}
	if got := rig.rules(t); len(got) != 1 || got[0].Rule != "Write" {
		t.Fatalf("rules = %+v, want the whole-tool Write", got)
	}

	r := rig.create(t, "read notes.txt")
	reqR := rig.waitPending(t, r.ID)
	if len(reqR.AlwaysAllow) != 1 || reqR.AlwaysAllow[0].Rule != "Read" {
		t.Fatalf("a Read call lists %+v, want the whole-tool Read", reqR.AlwaysAllow)
	}
	if res := rig.alwaysAllow(t, r.ID, reqR.RequestID, "s0"); res.Code != http.StatusOK {
		t.Fatalf("always allow Read = %d: %s", res.Code, res.Body)
	}
}

// TestAlwaysAllowRefusesARuleWithShellControl: a command that chains
// another is never stored as ONE rule. A chain with `;`, `&&` or `||` is
// offered as one rule per part (IMM-2580); a pipe or substitution is offered
// nothing.
func TestAlwaysAllowRefusesARuleWithShellControl(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	p := rig.create(t, "run ls | wc -l")
	piped := rig.waitPending(t, p.ID)
	// Only the whole-tool option (IMM-2904): no rule built from the pipe.
	if len(piped.AlwaysAllow) != 1 || piped.AlwaysAllow[0].SuggestionID != wholeToolOptionID {
		t.Fatalf("always_allow = %+v, want only the whole-tool option for a piped command", piped.AlwaysAllow)
	}
	if res := rig.alwaysAllow(t, p.ID, piped.RequestID, ""); res.Code != http.StatusUnprocessableEntity {
		t.Fatalf("always allow = %d: %s, want 422", res.Code, res.Body)
	}
	a := rig.create(t, "run ls; rm -rf /")
	req := rig.waitPending(t, a.ID)
	for _, o := range req.AlwaysAllow {
		if strings.ContainsAny(o.RuleContent, ";&|") {
			t.Fatalf("a rule with a separator is on offer: %+v", o)
		}
		for _, r := range o.Rules {
			if strings.ContainsAny(r.RuleContent, ";&|") {
				t.Fatalf("a rule with a separator is on offer: %+v", o)
			}
		}
	}
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusUnprocessableEntity {
		t.Fatalf("always allow = %d: %s, want 422", res.Code, res.Body)
	}
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "nope"); res.Code != http.StatusUnprocessableEntity {
		t.Fatalf("always allow with an unknown suggestion = %d, want 422", res.Code)
	}
	// The compound option stores one rule per part, and no other.
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, compoundOptionID); res.Code != http.StatusOK {
		t.Fatalf("always allow compound = %d: %s", res.Code, res.Body)
	}
	var got []string
	for _, r := range rig.rules(t) {
		got = append(got, r.Rule)
	}
	if strings.Join(got, ",") != "Bash(ls),Bash(rm -rf /)" {
		t.Fatalf("stored = %v, want one rule per part", got)
	}
}

// TestAlwaysAllowNeedsAHarnessThatTakesRules: a harness that does not say
// project_permission_rules lists no options and refuses the route (409);
// Allow still works.
func TestAlwaysAllowNeedsAHarnessThatTakesRules(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, map[string]string{"FAKE_NO_RULES": "1"})
	a := rig.create(t, "run whoami")
	req := rig.waitPending(t, a.ID)
	if len(req.AlwaysAllow) != 0 {
		t.Fatalf("always_allow = %+v, want none", req.AlwaysAllow)
	}
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusConflict {
		t.Fatalf("always allow = %d: %s, want 409", res.Code, res.Body)
	}
	if got := rig.rules(t); len(got) != 0 {
		t.Fatalf("rules = %+v", got)
	}
	if code := rig.answer(t, a.ID, req.RequestID, map[string]any{"allow": true}); code != http.StatusOK {
		t.Fatalf("plain allow = %d", code)
	}
}

// TestAlwaysAllowOfAnAnsweredRequestStoresNothing: a request that is no
// longer pending lists no options, so the route answers 409 before it
// stores anything.
func TestAlwaysAllowOfAnAnsweredRequestStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	a := rig.create(t, "run date")
	req := rig.waitPending(t, a.ID)
	if code := rig.answer(t, a.ID, req.RequestID, map[string]any{"allow": true}); code != http.StatusOK {
		t.Fatalf("allow = %d", code)
	}
	rig.waitTurns(t, a.ID, 1)
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusConflict {
		t.Fatalf("always allow of an answered request = %d, want 409", res.Code)
	}
	// Not pending: the options are gone with the request.
	if got := rig.rules(t); len(got) != 0 {
		t.Fatalf("rules = %+v", got)
	}
}

// TestAlwaysAllowStoreFailure: a rule that cannot be stored is a 500 and the
// call stays held.
func TestAlwaysAllowStoreFailure(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	a := rig.create(t, "run hostname")
	req := rig.waitPending(t, a.ID)
	rig.db.mu.Lock()
	rig.db.failRules = true
	rig.db.mu.Unlock()
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusInternalServerError {
		t.Fatalf("always allow with a failing store = %d, want 500", res.Code)
	}
	if got := pendingRequests(rig.get(t, a.ID)); len(got) != 1 || got[0].Answered {
		t.Fatalf("after the 500: %+v, want the request pending and unanswered", got)
	}
}

func TestValidateAlwaysAllow(t *testing.T) {
	t.Parallel()
	ok := [][2]string{
		{"Read", ""}, {"Grep", ""}, {"Glob", ""},
		{"Bash", "npm test"}, {"Bash", "git status:*"}, {"WebFetch", "domain:example.com"},
		// IMM-2904 (owner decision 2026-11-30): a whole-tool rule for any tool.
		{"Write", ""}, {"Edit", ""}, {"Bash", ""}, {"WebFetch", ""}, {"WebSearch", ""}, {"mcp__x__y", ""},
	}
	for _, c := range ok {
		if err := validateAlwaysAllow(c[0], c[1]); err != nil {
			t.Errorf("%v refused: %v", c, err)
		}
	}
	bad := [][2]string{
		{"", ""}, {"mcp__huddle_mail__send_email", ""}, {"mcp__my_x__y", ""}, {"mcp__x__*", ""}, {"mcp__x", ""},
		// A tool name must be a tool's own, and some tools no rule can name.
		{"*", ""}, {" Foo", ""}, {"Bash(rm -rf)", ""}, {"Foo-Bar", ""}, {"AskUserQuestion", ""}, {"Agent", ""}, {"Task", ""}, {"SendMessage", ""},
		{"Bash", "   "}, {"Bash", "ls; rm"}, {"Bash", "ls | sh"}, {"Bash", "echo $HOME"}, {"Bash", "ls *"}, {"Bash", "a\nb"},
		{"Bash", ":*"}, {"WebFetch", "example.com"}, {"WebFetch", "domain:a b"},
		{"Edit", "src/**"}, {"Read", "src/**"},
		{"Bash", strings.Repeat("a", maxRuleContent+1)},
	}
	for _, c := range bad {
		if err := validateAlwaysAllow(c[0], c[1]); err == nil {
			t.Errorf("%v accepted", c)
		}
	}
}

// The route stores the candidate the client named, not the first one.
func TestPickCandidate(t *testing.T) {
	t.Parallel()
	cs := alwaysAllowCandidates(&state.PermissionRequest{ToolName: "Bash", InputJSON: `{"command":"x"}`, Suggestions: []state.PermissionSuggestion{
		{ID: "s0", Allow: true, ToolName: "Bash", RuleContent: "npm test:*"},
		{ID: "s1", Allow: true, ToolName: "Bash", RuleContent: "npm run build"},
	}}, nil)
	if c := pickCandidate(cs, "s1"); c == nil || c.opt.Rule != "Bash(npm run build)" {
		t.Fatalf("pick s1 = %+v", c)
	}
	if c := pickCandidate(cs, "s0"); c == nil || c.opt.Rule != "Bash(npm test:*)" {
		t.Fatalf("pick s0 = %+v", c)
	}
	if c := pickCandidate(cs, ""); c != nil {
		t.Fatalf("pick of the built rule with suggestions on offer = %+v, want none", c)
	}
	if c := pickCandidate(cs, "s9"); c != nil {
		t.Fatalf("pick of an unknown id = %+v", c)
	}
}

func TestRuleFromCall(t *testing.T) {
	t.Parallel()
	cases := []struct {
		tool, in              string
		truncated             bool
		wantTool, wantContent string
		ok                    bool
	}{
		{"Bash", `{"command":" npm test "}`, false, "Bash", "npm test", true},
		{"Bash", `{"command":"npm te`, true, "", "", false},
		{"Bash", `{"command":"npm test"}`, true, "", "", false},
		{"Bash", `not json`, false, "", "", false},
		{"Bash", `{"command":""}`, false, "", "", false},
		{"WebFetch", `{"url":"https://Example.COM/a/b?c=d"}`, false, "WebFetch", "domain:example.com", true},
		{"WebFetch", `{"url":"/relative"}`, false, "", "", false},
		{"Read", `{"file_path":"x"}`, true, "Read", "", true},
		{"Write", `{"file_path":"x"}`, false, "", "", false},
	}
	for _, c := range cases {
		tool, content, ok := ruleFromCall(c.tool, c.in, c.truncated)
		if tool != c.wantTool || content != c.wantContent || ok != c.ok {
			t.Errorf("ruleFromCall(%q, %q, %v) = %q %q %v, want %q %q %v", c.tool, c.in, c.truncated, tool, content, ok, c.wantTool, c.wantContent, c.ok)
		}
	}
}

// With suggestions that can be stored, the options are those and not the
// rule built from the call; with none that can, the call's own rule.
func TestAlwaysAllowCandidates(t *testing.T) {
	t.Parallel()
	p := state.PermissionRequest{ToolName: "Bash", InputJSON: `{"command":"npm test"}`, Suggestions: []state.PermissionSuggestion{
		{ID: "s0", Allow: true, ToolName: "Bash", RuleContent: "npm test:*"},
		{ID: "s1", Allow: true, ToolName: "Bash", RuleContent: "npm run build"},
		{ID: "s2", Allow: false, ToolName: "Bash", RuleContent: "rm:*"},
		{ID: "s3", Allow: true},
	}}
	var got []string
	for _, o := range alwaysAllowOptions(p, nil) {
		got = append(got, o.SuggestionID+"="+o.Rule)
	}
	if strings.Join(got, ",") != "s0=Bash(npm test:*),s1=Bash(npm run build),whole-tool=Bash" {
		t.Fatalf("options = %v", got)
	}
	p.Suggestions = []state.PermissionSuggestion{{ID: "s0", Allow: true, ToolName: "Bash", RuleContent: "a;b"}}
	got = nil
	for _, o := range alwaysAllowOptions(p, nil) {
		got = append(got, o.SuggestionID+"="+o.Rule)
	}
	if strings.Join(got, ",") != "=Bash(npm test),whole-tool=Bash" {
		t.Fatalf("options with no storable suggestion = %v, want the rule built from the call", got)
	}
}

// ruleGate is server/testdata/rule_gate.json, which harnesses/claude's
// runner.test.ts checks against its own matcher.
type ruleGate struct {
	Runners []string `json:"runners"`
	Cases   []struct {
		Tool    string `json:"tool"`
		Content string `json:"content"`
		Harness bool   `json:"harness"`
		Server  bool   `json:"server"`
	} `json:"cases"`
}

func loadRuleGate(t *testing.T) ruleGate {
	t.Helper()
	b, err := os.ReadFile("testdata/rule_gate.json")
	if err != nil {
		t.Fatal(err)
	}
	var g ruleGate
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 30 || len(g.Runners) < 40 {
		t.Fatalf("the gate file holds %d cases and %d runners; the control is broken", len(g.Cases), len(g.Runners))
	}
	return g
}

// The server's runner list and gate agree with the shared table, and the
// harness's agree with it in runner.test.ts: Huddle never stores a rule the
// harness would not enforce.
func TestRuleGateAgreesWithTheHarness(t *testing.T) {
	t.Parallel()
	g := loadRuleGate(t)
	var got []string
	for r := range commandRunners {
		got = append(got, r)
	}
	sort.Strings(got)
	want := append([]string(nil), g.Runners...)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("command runners = %v, want %v", got, want)
	}
	for _, c := range g.Cases {
		err := validateAlwaysAllow(c.Tool, c.Content)
		if (err == nil) != c.Server {
			t.Errorf("%s(%q): stored = %v, table says %v (%v)", c.Tool, c.Content, err == nil, c.Server, err)
		}
		if c.Server && !c.Harness {
			t.Errorf("%s(%q) is stored but the harness would not enforce it", c.Tool, c.Content)
		}
	}
}

// A command that itself ends in :* is never stored or listed as an exact
// rule: the harness would read it as a prefix.
func TestExactCommandEndingInPrefixWildcardIsRefused(t *testing.T) {
	t.Parallel()
	if tool, content, ok := ruleFromCall("Bash", `{"command":"rm build:*"}`, false); ok {
		t.Fatalf("ruleFromCall built %q %q", tool, content)
	}
	if validateExactCommand("rm build:*") == nil {
		t.Fatal("validateExactCommand accepted rm build:*")
	}
	p := state.PermissionRequest{ToolName: "Bash", InputJSON: `{"command":"rm build:*"}`}
	if got := alwaysAllowOptions(p, nil); len(got) != 1 || got[0].SuggestionID != wholeToolOptionID {
		t.Fatalf("options = %+v, want only the whole-tool option", got)
	}
	// A prefix rule from the SDK is still fine.
	if validateAlwaysAllow("Bash", "git status:*") != nil {
		t.Fatal("git status:* refused")
	}
}

// flakyRules makes the rules sent to a harness fail while fail is set.
type flakyRules struct {
	LabLauncher
	fail *atomic.Bool
}

func (f flakyRules) Launch(ctx context.Context, spec runtime.Spec) (LabSession, error) {
	s, err := f.LabLauncher.Launch(ctx, spec)
	if err != nil {
		return nil, err
	}
	return &flakySession{Session: s.(*hub.Session), fail: f.fail}, nil
}

type flakySession struct {
	*hub.Session
	fail *atomic.Bool
}

func (s *flakySession) SetPermissionRules(ctx context.Context, rules []*harnessv1.PermissionRule) error {
	if s.fail.Load() {
		return errors.New("stream broken")
	}
	return s.Session.SetPermissionRules(ctx, rules)
}

func shortRetries(t *testing.T) {
	t.Helper()
	old := ruleRetryWait
	ruleRetryWait = time.Millisecond
	t.Cleanup(func() { ruleRetryWait = old })
}

// A deleted rule that cannot be taken away from a running harness must not
// keep allowing: after the retries the session is stopped and the
// delete's answer says so. A rule that cannot be delivered after an add
// leaves the session running and is reported.
func TestDeletedRuleThatCannotBeDeliveredStopsTheSession(t *testing.T) {
	// Serial: shortRetries sets the package variable ruleRetryWait.
	shortRetries(t)
	var fail atomic.Bool
	rig := newPermissionRigWith(t, nil, func(l LabLauncher) LabLauncher { return flakyRules{l, &fail} })
	a := rig.create(t, "run echo one")
	req := rig.waitPending(t, a.ID)
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusOK {
		t.Fatalf("always allow = %d: %s", res.Code, res.Body)
	}
	rig.waitTurns(t, a.ID, 1)
	rules := rig.rules(t)

	fail.Store(true)
	code, stopped := rig.deleteRuleBody(t, rules[0].ID)
	if code != http.StatusOK || len(stopped) != 1 || stopped[0] != a.ID {
		t.Fatalf("delete = %d, stopped %v, want 200 and the session stopped", code, stopped)
	}
	waitUntil(t, "the session stopped", func() bool { return rig.get(t, a.ID).Body.Conversation.Status == SessionStopped })
}

func TestDeletedRuleDeliveredStopsNothing(t *testing.T) {
	// Serial: shortRetries sets the package variable ruleRetryWait.
	shortRetries(t)
	var fail atomic.Bool
	rig := newPermissionRigWith(t, nil, func(l LabLauncher) LabLauncher { return flakyRules{l, &fail} })
	a := rig.create(t, "run echo one")
	req := rig.waitPending(t, a.ID)
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusOK {
		t.Fatalf("always allow = %d", res.Code)
	}
	rig.waitTurns(t, a.ID, 1)
	code, stopped := rig.deleteRuleBody(t, rig.rules(t)[0].ID)
	if code != http.StatusOK || len(stopped) != 0 {
		t.Fatalf("delete = %d, stopped %v, want none stopped", code, stopped)
	}
	if got := rig.get(t, a.ID).Body.Conversation.Status; got != SessionIdle {
		t.Fatalf("status = %q, want idle", got)
	}
}

// A send that fails once and then works is retried, not given up on.
func TestRuleSendIsRetried(t *testing.T) {
	// Serial: shortRetries sets the package variable ruleRetryWait.
	shortRetries(t)
	var fails atomic.Int32
	failing := &countedFail{n: &fails}
	rig := newPermissionRigWith(t, nil, func(l LabLauncher) LabLauncher { return failing.wrap(l) })
	a := rig.create(t, "run echo one")
	req := rig.waitPending(t, a.ID)
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusOK {
		t.Fatalf("always allow = %d", res.Code)
	}
	rig.waitTurns(t, a.ID, 1)
	fails.Store(2) // the next two sends fail, the third works
	code, stopped := rig.deleteRuleBody(t, rig.rules(t)[0].ID)
	if code != http.StatusOK || len(stopped) != 0 {
		t.Fatalf("delete = %d, stopped %v, want the third attempt to deliver", code, stopped)
	}
}

type countedFail struct{ n *atomic.Int32 }

func (c *countedFail) wrap(l LabLauncher) LabLauncher { return countedLauncher{l, c.n} }

type countedLauncher struct {
	LabLauncher
	n *atomic.Int32
}

func (f countedLauncher) Launch(ctx context.Context, spec runtime.Spec) (LabSession, error) {
	s, err := f.LabLauncher.Launch(ctx, spec)
	if err != nil {
		return nil, err
	}
	return &countedSession{Session: s.(*hub.Session), n: f.n}, nil
}

type countedSession struct {
	*hub.Session
	n *atomic.Int32
}

func (s *countedSession) SetPermissionRules(ctx context.Context, rules []*harnessv1.PermissionRule) error {
	if s.n.Add(-1) >= 0 {
		return errors.New("stream broken")
	}
	s.n.Store(0)
	return s.Session.SetPermissionRules(ctx, rules)
}

func TestAddedRuleThatCannotBeDeliveredIsReported(t *testing.T) {
	// Serial: shortRetries sets the package variable ruleRetryWait.
	shortRetries(t)
	var fail atomic.Bool
	rig := newPermissionRigWith(t, nil, func(l LabLauncher) LabLauncher { return flakyRules{l, &fail} })
	a := rig.create(t, "run echo one")
	req := rig.waitPending(t, a.ID)
	fail.Store(true)
	res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0")
	if res.Code != http.StatusOK {
		t.Fatalf("always allow = %d: %s", res.Code, res.Body)
	}
	var out struct {
		Undelivered []string `json:"undelivered_conversations"`
	}
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil || len(out.Undelivered) != 1 || out.Undelivered[0] != a.ID {
		t.Fatalf("answer = %s, want the session listed as undelivered", res.Body)
	}
	rig.waitTurns(t, a.ID, 1)
	if got := rig.get(t, a.ID).Body.Conversation.Status; got != SessionIdle {
		t.Fatalf("status = %q, an undelivered add must not stop the session", got)
	}
}

// The add route also needs PermissionPrompts: Answer.
func TestAlwaysAllowNeedsAnswerAsWellAsCreate(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	a := rig.create(t, "run uptime")
	req := rig.waitPending(t, a.ID)
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, rulesRead, rulesCreate))
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusForbidden {
		t.Fatalf("always allow with Create but not Answer = %d: %s, want 403", res.Code, res.Body)
	}
	if got := rig.rules(t); len(got) != 0 {
		t.Fatalf("a refused request stored a rule: %+v", got)
	}
	if got := pendingRequests(rig.get(t, a.ID)); len(got) != 1 || got[0].Answered {
		t.Fatalf("after the 403: %+v, want the request pending", got)
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, rulesRead, rulesCreate, promptAnswer))
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusOK {
		t.Fatalf("always allow with both = %d: %s", res.Code, res.Body)
	}
}

// The gate for a rule built from a call is the exact-command one.
func TestValidateBuilt(t *testing.T) {
	t.Parallel()
	if validateBuilt("Bash", "rm build:*") == nil {
		t.Error("a built Bash rule ending in :* was accepted")
	}
	if validateBuilt("Bash", "rm build") != nil {
		t.Error("a plain built Bash rule was refused")
	}
	if validateBuilt("WebFetch", "domain:example.com") != nil || validateBuilt("Write", "x") == nil {
		t.Error("validateBuilt does not fall through to validateAlwaysAllow")
	}
}

// A delete whose list cannot be read afterwards cannot show any harness the
// new list, so every running session of the project is stopped rather
// than left with a rule that may be gone.
func TestDeleteWithAnUnreadableListStopsTheProject(t *testing.T) {
	// Serial: shortRetries sets the package variable ruleRetryWait.
	shortRetries(t)
	rig := newPermissionRig(t, nil)
	a := rig.create(t, "run echo one")
	req := rig.waitPending(t, a.ID)
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusOK {
		t.Fatalf("always allow = %d", res.Code)
	}
	rig.waitTurns(t, a.ID, 1)
	rules := rig.rules(t)
	rig.db.mu.Lock()
	rig.db.failRulesList = true
	rig.db.mu.Unlock()
	code, stopped := rig.deleteRuleBody(t, rules[0].ID)
	if code != http.StatusOK || len(stopped) != 1 || stopped[0] != a.ID {
		t.Fatalf("delete = %d, stopped %v, want the session stopped", code, stopped)
	}
}

// Without an authorizer the route cannot tell who may answer, so it refuses.
func TestAlwaysAllowFailsClosedWithoutAnAuthorizer(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	a := rig.create(t, "run echo one")
	req := rig.waitPending(t, a.ID)
	rig.api.WithActivityAccess(ActivityAccess{})
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, "s0"); res.Code != http.StatusForbidden {
		t.Fatalf("always allow with no authorizer = %d: %s, want 403", res.Code, res.Body)
	}
	if got := rig.rules(t); len(got) != 0 {
		t.Fatalf("rules = %+v", got)
	}
}

// addRule is POST .../permission-rules with the given tool and content.
func (rig *convAPIRig) addRule(t *testing.T, tool, content string) (int, ProjectPermissionRule, string) {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"tool_name": tool, "rule_content": content})
	rec := rig.do(t, http.MethodPost, convPath(ProjectPermissionRulesPath, rig.project, ""), string(b))
	var out struct {
		Rule        ProjectPermissionRule `json:"rule"`
		Undelivered []string              `json:"undelivered_conversations"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Rule, rec.Body.String()
}

// TestCreatePermissionRule (IMM-2900): a person adds a rule from project
// settings, it is listed with who and when, and adding it again returns the
// one the project has.
func TestCreatePermissionRule(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	code, r, body := rig.addRule(t, "WebFetch", "domain:www.amazon.com.au")
	if code != http.StatusCreated {
		t.Fatalf("add = %d: %s", code, body)
	}
	if r.Rule != "WebFetch(domain:www.amazon.com.au)" || r.ToolName != "WebFetch" || r.RuleContent != "domain:www.amazon.com.au" || r.CreatedBy != testSub || r.CreatedAt.IsZero() || r.ID == "" {
		t.Fatalf("rule = %+v", r)
	}
	if got := rig.rules(t); len(got) != 1 || got[0].ID != r.ID {
		t.Fatalf("rules = %+v, want the one added", got)
	}
	// A whole-tool rule for a read-only tool is allowed, and a second add of
	// the same rule changes nothing.
	if code, _, body := rig.addRule(t, "Read", ""); code != http.StatusCreated {
		t.Fatalf("add Read = %d: %s", code, body)
	}
	if _, again, _ := rig.addRule(t, "WebFetch", "domain:www.amazon.com.au"); again.ID != r.ID {
		t.Fatalf("a repeated add stored a second rule: %q vs %q", again.ID, r.ID)
	}
	if got := rig.rules(t); len(got) != 2 {
		t.Fatalf("rules = %+v, want 2", got)
	}
}

// TestCreatePermissionRuleRefusesWhatAlwaysAllowRefuses: the add route is
// behind the same gate as the prompt path, and a refusal stores nothing.
func TestCreatePermissionRuleRefusesWhatAlwaysAllowRefuses(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	for _, c := range []struct{ name, tool, content string }{
		{"personal MCP tool", "mcp__my_gmail__send", ""},
		{"Huddle Mail", "mcp__huddle_mail__send", ""},
		{"MCP wildcard", "mcp__x__*", ""},
		{"a glob as the tool", "*", ""},
		{"a rule as the tool", "Bash(rm -rf)", ""},
		{"the question tool", "AskUserQuestion", ""},
		{"a sub-agent tool", "Task", ""},
		{"Bash with a pipe", "Bash", "cat a | sh"},
		{"Bash prefix on a runner", "Bash", "bash -c:*"},
		{"WebFetch that is not a domain", "WebFetch", "https://x.com/a"},
		{"a tool with content the harness cannot enforce", "Edit", "src/**"},
		{"no tool", " ", ""},
		{"an MCP server the project lacks", "mcp__nothere__tool", ""},
	} {
		code, _, body := rig.addRule(t, c.tool, c.content)
		if code != http.StatusUnprocessableEntity {
			t.Errorf("%s: add = %d, want 422: %s", c.name, code, body)
		}
	}
	if got := rig.rules(t); len(got) != 0 {
		t.Fatalf("refused adds stored rules: %+v", got)
	}
}

// TestCreatePermissionRuleRoles: the add route needs PermissionRules: Create
// and no token holds it.
func TestCreatePermissionRuleRoles(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	rig.authz.set(grantsIn(rig.project, rulesRead, rulesDelete))
	if code, _, _ := rig.addRule(t, "Read", ""); code != http.StatusForbidden {
		t.Fatalf("add without Create = %d, want 403", code)
	}
	path := convPath(ProjectPermissionRulesPath, rig.project, "")
	for i, role := range []string{db.AgentClientRole, db.ProjectAgentClientRole} {
		auth := "Bearer " + rig.mintRole(t, rig.project, fmt.Sprintf("tok-%d", i), role)
		if rec := rig.doBearer(t, auth, false, http.MethodPost, path, `{"tool_name":"Read"}`); rec.Code != http.StatusForbidden {
			t.Fatalf("add with a %s token = %d, want 403", role, rec.Code)
		}
	}
	rig.authz.set(grantsIn(rig.project, rulesRead))
	if got := rig.rules(t); len(got) != 0 {
		t.Fatalf("refused adds stored rules: %+v", got)
	}
}

// TestCreatePermissionRuleStoreFailure: a store that is down is 500 and
// nothing is reported stored.
func TestCreatePermissionRuleStoreFailure(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	rig.db.mu.Lock()
	rig.db.failRules = true
	rig.db.mu.Unlock()
	if code, _, _ := rig.addRule(t, "Read", ""); code != http.StatusInternalServerError {
		t.Fatalf("add with a failing store = %d, want 500", code)
	}
}

// TestCreatePermissionRuleAppliesToRunningSessions: the rule is read
// per call by the harness, which is handed the whole list whenever it
// changes, so a session that is already running (and the sub-agents it
// dispatches, which share its harness) honours a rule added from settings on
// its next call, with no relaunch.
func TestCreatePermissionRuleAppliesToRunningSessions(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	b := rig.create(t, "run echo hi")
	reqB := rig.waitPending(t, b.ID)
	if code := rig.answer(t, b.ID, reqB.RequestID, map[string]any{"allow": true}); code != http.StatusOK {
		t.Fatalf("allow b = %d", code)
	}
	rig.waitTurns(t, b.ID, 1)

	// Without a rule the same call is held again.
	if rec := rig.send(t, b.ID, "run echo hi"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d", rec.Code)
	}
	if done, held := rig.settle(t, b.ID, 2); len(held) != 1 || done != 1 {
		t.Fatalf("before the rule: %d turns done, held %+v, want the call held", done, held)
	}
	if code := rig.answer(t, b.ID, rig.waitPending(t, b.ID).RequestID, map[string]any{"allow": true}); code != http.StatusOK {
		t.Fatalf("allow b again = %d", code)
	}
	rig.waitTurns(t, b.ID, 2)

	if code, _, body := rig.addRule(t, "Bash", "echo hi"); code != http.StatusCreated {
		t.Fatalf("add = %d: %s", code, body)
	}
	if rec := rig.send(t, b.ID, "run echo hi"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d", rec.Code)
	}
	if done, held := rig.settleRan(t, b.ID, 3); len(held) != 0 || done != 3 {
		t.Fatalf("after the rule: %d turns done, held %+v, want the call to run unasked", done, held)
	}
}

// TestCreatePermissionRuleWholeToolBashAppliesToRunningSessions (IMM-2904): a
// project whole-tool Bash rule lets a running session's next Bash call run
// unasked, including one with a pipe that no pattern rule would ever match.
func TestCreatePermissionRuleWholeToolBashAppliesToRunningSessions(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	b := rig.create(t, "run ls | wc -l")
	reqB := rig.waitPending(t, b.ID)
	if code := rig.answer(t, b.ID, reqB.RequestID, map[string]any{"allow": true}); code != http.StatusOK {
		t.Fatalf("allow b = %d", code)
	}
	rig.waitTurns(t, b.ID, 1)
	if rec := rig.send(t, b.ID, "run ls | wc -l"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d", rec.Code)
	}
	if done, held := rig.settle(t, b.ID, 2); len(held) != 1 || done != 1 {
		t.Fatalf("before the rule: %d turns done, held %+v, want the piped call held", done, held)
	}
	if code := rig.answer(t, b.ID, rig.waitPending(t, b.ID).RequestID, map[string]any{"allow": true}); code != http.StatusOK {
		t.Fatalf("allow b again = %d", code)
	}
	rig.waitTurns(t, b.ID, 2)
	if code, _, body := rig.addRule(t, "Bash", ""); code != http.StatusCreated {
		t.Fatalf("add whole-tool Bash = %d: %s", code, body)
	}
	if rec := rig.send(t, b.ID, "run ls | wc -l"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d", rec.Code)
	}
	if done, held := rig.settleRan(t, b.ID, 3); len(held) != 0 || done != 3 {
		t.Fatalf("after the rule: %d turns done, held %+v, want the call to run unasked", done, held)
	}
}

// Choosing "every call to Bash" on a prompt stores the whole-tool rule.
func TestAlwaysAllowStoresTheWholeToolOption(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	a := rig.create(t, "run npm test")
	req := rig.waitPending(t, a.ID)
	if res := rig.alwaysAllow(t, a.ID, req.RequestID, wholeToolOptionID); res.Code != http.StatusOK {
		t.Fatalf("always allow whole-tool = %d: %s", res.Code, res.Body)
	}
	if got := rig.rules(t); len(got) != 1 || got[0].Rule != "Bash" || got[0].RuleContent != "" {
		t.Fatalf("rules = %+v, want the whole-tool Bash", got)
	}
}

// The whole-tool option is listed last, never twice, and never for a tool the
// gate refuses (IMM-2904).
func TestWholeToolCandidate(t *testing.T) {
	t.Parallel()
	cs := alwaysAllowCandidates(&state.PermissionRequest{ToolName: "WebSearch", InputJSON: `{"query":"x"}`}, nil)
	if len(cs) != 1 || cs[0].opt.SuggestionID != wholeToolOptionID || cs[0].opt.Rule != "WebSearch" || cs[0].err != nil {
		t.Fatalf("WebSearch candidates = %+v, want the whole-tool one only", cs)
	}
	// A project MCP tool is already offered as the exact tool: once.
	cs = alwaysAllowCandidates(&state.PermissionRequest{ToolName: "mcp__docs__search", InputJSON: `{}`}, nil)
	if len(cs) != 1 || cs[0].opt.SuggestionID != "" {
		t.Fatalf("project MCP tool candidates = %+v, want the built exact tool once", cs)
	}
	// Personal and Huddle Mail tools get no whole-tool option at all.
	for _, tool := range []string{"mcp__my_gmail__send", "mcp__huddle_mail__send_email"} {
		for _, c := range alwaysAllowCandidates(&state.PermissionRequest{ToolName: tool, InputJSON: `{}`}, nil) {
			if c.opt.SuggestionID == wholeToolOptionID || c.err == nil {
				t.Errorf("%s: candidate %+v is storable", tool, c)
			}
		}
	}
}

// TestCreatePermissionRuleRefusesPersonalAndMailToolsOfAttachedServers: the
// refusal for a personal or Huddle Mail tool comes from validateMCPToolRule,
// not from the missing-server check, which these servers would pass.
func TestCreatePermissionRuleRefusesPersonalAndMailToolsOfAttachedServers(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	rig.api.runner.mcp = &mcpProxy{servers: &fakeMCPServers{servers: map[string]MCPServerConfig{
		"docs": {Enabled: true}, "my_gmail": {Enabled: true}, HuddleMailServer: {Enabled: true},
	}}, client: &fakeMCPClient{}}
	if code, _, body := rig.addRule(t, "mcp__docs__search", ""); code != http.StatusCreated {
		t.Fatalf("a project server's tool = %d, want 201 (the server check passes): %s", code, body)
	}
	for _, tool := range []string{"mcp__my_gmail__send", "mcp__huddle_mail__send"} {
		code, _, body := rig.addRule(t, tool, "")
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, "always asks") {
			t.Errorf("%s = %d, want 422 from the tool gate: %s", tool, code, body)
		}
	}
	if got := rig.rules(t); len(got) != 1 {
		t.Fatalf("rules = %+v, want only the docs rule", got)
	}
}

// TestProjectPermissionRulesListIsTheEffectiveList (IMM-2906): the project's
// list carries every rule's tier and switch state, and the project's delete
// route only ever deletes a project rule: an inherited rule's id is 404 and
// the rule stays.
func TestProjectPermissionRulesListIsTheEffectiveList(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	_, own, body := rig.addRule(t, "Bash", "make")
	if own.ID == "" {
		t.Fatalf("add: %s", body)
	}
	pid := mustUUID(t, rig.project)
	orgID, _ := newUUID()
	instID, _ := newUUID()
	rig.db.inheritedRules = map[pgtype.UUID][]sqlc.ListProjectPermissionRuleViewRow{pid: {
		{ID: orgID, Tier: MCPTierOrganization, ToolName: "WebSearch", CreatedBy: "u", SwitchedOff: true},
		{ID: instID, Tier: MCPTierInstall, ToolName: "Grep", CreatedBy: "u"},
	}}
	got := map[string]ProjectPermissionRule{}
	for _, r := range rig.rules(t) {
		got[r.Rule] = r
	}
	if len(got) != 3 {
		t.Fatalf("rules = %+v, want 3", got)
	}
	for rule, want := range map[string]struct {
		tier string
		off  bool
	}{"Bash(make)": {"project", false}, "WebSearch": {"organization", true}, "Grep": {"install", false}} {
		if g := got[rule]; g.Tier != want.tier || g.SwitchedOff != want.off {
			t.Errorf("%s = tier %q off %v, want %q %v", rule, g.Tier, g.SwitchedOff, want.tier, want.off)
		}
	}
	for _, id := range []pgtype.UUID{orgID, instID} {
		if code := rig.deleteRule(t, uuidString(id)); code != http.StatusNotFound {
			t.Errorf("project delete of inherited rule %s = %d, want 404", uuidString(id), code)
		}
	}
	if len(rig.rules(t)) != 3 {
		t.Error("the project delete route removed an inherited rule")
	}
	if code := rig.deleteRule(t, own.ID); code != http.StatusOK {
		t.Errorf("project delete of its own rule = %d", code)
	}
}
