package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Permission modes (IMM-2581), end to end through the real hub and the fake
// harness: Auto answers every held call itself, and the stream still shows
// each one.

func (rig *convAPIRig) setMode(t *testing.T, id, mode string) (int, ConversationPermissionModeOutput) {
	t.Helper()
	rec := rig.do(t, http.MethodPut, convPath(ConversationPermissionModePath, rig.project, id), fmt.Sprintf(`{"mode":%q}`, mode))
	var out ConversationPermissionModeOutput
	_ = json.Unmarshal(rec.Body.Bytes(), &out.Body)
	return rec.Code, out
}

func (rig *convAPIRig) setProjectMode(t *testing.T, mode string) int {
	t.Helper()
	return rig.do(t, http.MethodPut, convPath(ProjectPermissionModePath, rig.project, ""), fmt.Sprintf(`{"mode":%q}`, mode)).Code
}

func (rig *convAPIRig) projectMode(t *testing.T) (int, string) {
	t.Helper()
	rec := rig.do(t, http.MethodGet, convPath(ProjectPermissionModePath, rig.project, ""), "")
	var out ProjectPermissionModeOutput
	_ = json.Unmarshal(rec.Body.Bytes(), &out.Body)
	return rec.Code, out.Body.Mode
}

// modeAudits are the permission_mode audit subjects written so far.
func (rig *convAPIRig) modeAudits() []string {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	var out []string
	for _, a := range rig.db.modeAudits {
		out = append(out, a.Actor+"|"+a.Kind+"|"+a.Action+"|"+a.Subject)
	}
	return out
}

// answeredBy are the stored resolutions as outcome/answered_by, once at
// least n are stored (the run writes its events a moment after they
// happen).
func (rig *convAPIRig) answeredBy(t *testing.T, id string, n int) []string {
	t.Helper()
	pollFor(5*time.Second, func() bool { return len(rig.resolutions(t, id)) >= n })
	var out []string
	for _, r := range rig.resolutions(t, id) {
		out = append(out, strings.TrimSuffix(r, "/"))
	}
	return out
}

const autoResolution = "PERMISSION_OUTCOME_ALLOWED/PERMISSION_ANSWERER_AUTO"

// newModeRig is a permission rig whose runs sweep for Auto prompts only every
// hour, so a test that expects a prompt allowed at once is proving the
// event and route paths, not the backstop sweep.
func newModeRig(t *testing.T) *convAPIRig {
	t.Helper()
	rig := newPermissionRig(t, nil)
	rig.api.runner.permissionModeSweepEvery = time.Hour
	return rig
}

// TestAutoModeAllowsHeldCallsAndStaysVisible: a session in Ask mode
// holds its call; turning Auto on allows that pending prompt (counted in the
// answer) and the next calls run without one. Every call is in the stream:
// a permission_requested followed by a permission_resolved allowed by AUTO,
// with no answerer, and the session reads auto.
func TestAutoModeAllowsHeldCallsAndStaysVisible(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run ls")
	rig.waitPending(t, c.ID)
	if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAsk {
		t.Fatalf("mode before = %q, want ask", got)
	}

	code, out := rig.setMode(t, c.ID, PermissionModeAuto)
	if code != http.StatusOK || out.Body.Mode != PermissionModeAuto || out.Body.PreviousMode != PermissionModeAsk || out.Body.AllowedPending != 1 {
		t.Fatalf("set auto = %d %+v, want 200 auto from ask with 1 pending allowed", code, out.Body)
	}
	rig.waitTurns(t, c.ID, 1)
	if got := rig.waitLastMessage(t, c.ID, "ran ls"); got != "ran ls" {
		t.Fatalf("the pending call's result = %q, want it to have run", got)
	}

	// The next call arrives with Auto on: never held.
	if res := rig.send(t, c.ID, "run pwd"); res.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", res.Code, res.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	if got := rig.waitLastMessage(t, c.ID, "ran pwd"); got != "ran pwd" {
		t.Fatalf("last message = %q, want ran pwd", got)
	}
	if got := pendingRequests(rig.get(t, c.ID)); len(got) != 0 {
		t.Fatalf("pending after Auto = %+v, want none", got)
	}
	if got := rig.answeredBy(t, c.ID, 2); len(got) != 2 || got[0] != autoResolution || got[1] != autoResolution {
		t.Fatalf("stored resolutions = %v, want two allowed by AUTO", got)
	}
	pollFor(5*time.Second, func() bool {
		k := rig.storedKinds(c.ID)
		return k["permission_requested"] == 2 && k["permission_resolved"] == 2
	})
	if k := rig.storedKinds(c.ID); k["permission_requested"] != 2 || k["permission_resolved"] != 2 {
		t.Fatalf("stored kinds = %v, want both calls visible as requested and resolved", k)
	}
	if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAuto {
		t.Fatalf("mode after = %q, want auto", got)
	}
}

// TestAutoModeHasNoDenyList (IMM-2622): in Auto the calls the old deny list
// held run with no prompt, and each is still in the stream as
// a permission_requested then a permission_resolved by AUTO.
func TestAutoModeHasNoDenyList(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, text, ran string }{
		{"a parse failure", "run echo 'unbalanced", "ran echo 'unbalanced"},
		{"env", "run env", "ran env"},
		{"a force push", "run git push --force origin main", "ran git push --force origin main"},
		{"a read of a key", "read ~/.ssh/id_rsa", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newModeRig(t)
			if code := rig.setProjectMode(t, PermissionModeAuto); code != http.StatusOK {
				t.Fatalf("set default = %d", code)
			}
			c := rig.create(t, tc.text)
			rig.waitTurns(t, c.ID, 1)
			if tc.ran != "" {
				if got := rig.waitLastMessage(t, c.ID, tc.ran); got != tc.ran {
					t.Fatalf("last message = %q, want %q", got, tc.ran)
				}
			}
			if got := pendingRequests(rig.get(t, c.ID)); len(got) != 0 {
				t.Fatalf("pending = %+v, want none", got)
			}
			if got := rig.answeredBy(t, c.ID, 1); len(got) != 1 || got[0] != autoResolution {
				t.Fatalf("resolutions = %v, want one allowed by AUTO", got)
			}
			pollFor(5*time.Second, func() bool {
				k := rig.storedKinds(c.ID)
				return k["permission_requested"] == 1 && k["permission_resolved"] == 1
			})
			if k := rig.storedKinds(c.ID); k["permission_requested"] != 1 || k["permission_resolved"] != 1 {
				t.Fatalf("stored kinds = %v, want the call visible as requested and resolved", k)
			}
		})
	}
}

// TestAskModeStillHoldsAndTurningAskBackStopsAuto: Ask holds a call for a
// person (as before); after Auto then Ask the next call is held again.
func TestAskModeStillHoldsAndTurningAskBackStopsAuto(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run one")
	req := rig.waitPending(t, c.ID)
	if code := rig.answer(t, c.ID, req.RequestID, map[string]any{"allow": true}); code != http.StatusOK {
		t.Fatalf("allow = %d", code)
	}
	rig.waitTurns(t, c.ID, 1)
	if code, _ := rig.setMode(t, c.ID, PermissionModeAuto); code != http.StatusOK {
		t.Fatalf("auto = %d", code)
	}
	if code, out := rig.setMode(t, c.ID, PermissionModeAsk); code != http.StatusOK || out.Body.PreviousMode != PermissionModeAuto || out.Body.AllowedPending != 0 {
		t.Fatalf("ask = %d %+v", code, out.Body)
	}
	rig.send(t, c.ID, "run two")
	held := rig.waitPending(t, c.ID)
	if held.ToolName != "Bash" || held.Answered {
		t.Fatalf("held = %+v, want a pending Bash call", held)
	}
	if got := rig.answeredBy(t, c.ID, 1); len(got) != 1 || strings.Contains(got[0], "AUTO") {
		t.Fatalf("resolutions = %v, want only the person's", got)
	}
}

// TestProjectDefaultModeAppliesToNewSessionsOnly: a project default of
// auto starts a new session in Auto (its first call is never held) and
// leaves one that exists in Ask.
func TestProjectDefaultModeAppliesToNewSessionsOnly(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	if code, mode := rig.projectMode(t); code != http.StatusOK || mode != PermissionModeAsk {
		t.Fatalf("default before = %d %q, want ask", code, mode)
	}
	old := rig.create(t, "run first")
	rig.waitPending(t, old.ID)

	if code := rig.setProjectMode(t, PermissionModeAuto); code != http.StatusOK {
		t.Fatalf("set default = %d", code)
	}
	if code, mode := rig.projectMode(t); code != http.StatusOK || mode != PermissionModeAuto {
		t.Fatalf("default after = %d %q, want auto", code, mode)
	}
	fresh := rig.create(t, "run second")
	rig.waitTurns(t, fresh.ID, 1)
	if got := rig.answeredBy(t, fresh.ID, 1); len(got) != 1 || got[0] != autoResolution {
		t.Fatalf("new session's resolutions = %v, want AUTO from the first call", got)
	}
	if got := rig.get(t, fresh.ID).Body.Conversation.PermissionMode; got != PermissionModeAuto {
		t.Fatalf("new session's mode = %q, want auto", got)
	}
	// The existing one kept Ask: still held.
	if got := pendingRequests(rig.get(t, old.ID)); len(got) != 1 {
		t.Fatalf("existing session pending = %+v, want its prompt still held", got)
	}
	if got := rig.get(t, old.ID).Body.Conversation.PermissionMode; got != PermissionModeAsk {
		t.Fatalf("existing session's mode = %q, want ask", got)
	}
}

// TestPermissionModeRightsAreAnswerToTurnAutoOffAndBothToTurnItOn: the
// routes' own permission is PermissionPrompts: Answer, which is all that turning
// Auto off (or making Ask the default) takes; turning Auto on, or making it
// the default, also needs PermissionRules: Create; a project token holds
// neither; the project default's read needs PermissionRules: Read. Refused
// requests change and audit nothing.
func TestPermissionModeRightsAreAnswerToTurnAutoOffAndBothToTurnItOn(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run ls")
	rig.waitPending(t, c.ID)

	// Neither right.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, rulesRead, rulesDelete))
	for _, mode := range []string{PermissionModeAuto, PermissionModeAsk} {
		if code, _ := rig.setMode(t, c.ID, mode); code != http.StatusForbidden {
			t.Fatalf("%s without Answer = %d, want 403", mode, code)
		}
		if code := rig.setProjectMode(t, mode); code != http.StatusForbidden {
			t.Fatalf("default %s without Answer = %d, want 403", mode, code)
		}
	}
	// Create alone is not enough either: the route needs Answer.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, rulesCreate))
	if code, _ := rig.setMode(t, c.ID, PermissionModeAsk); code != http.StatusForbidden {
		t.Fatalf("ask with Create only = %d, want 403", code)
	}
	if code, _ := rig.setMode(t, c.ID, PermissionModeAuto); code != http.StatusForbidden {
		t.Fatalf("auto with Create only = %d, want 403", code)
	}
	path := convPath(ConversationPermissionModePath, rig.project, c.ID)
	for i, role := range []string{db.AgentClientRole, db.ProjectAgentClientRole} {
		auth := "Bearer " + rig.mintRole(t, rig.project, fmt.Sprintf("mode-tok-%d", i), role)
		if rec := rig.doBearer(t, auth, false, http.MethodPut, path, `{"mode":"auto"}`); rec.Code != http.StatusForbidden {
			t.Fatalf("auto with a %s token = %d, want 403", role, rec.Code)
		}
		if rec := rig.doBearer(t, auth, false, http.MethodPut, convPath(ProjectPermissionModePath, rig.project, ""), `{"mode":"auto"}`); rec.Code != http.StatusForbidden {
			t.Fatalf("default with a %s token = %d, want 403", role, rec.Code)
		}
	}
	if got := rig.modeAudits(); len(got) != 0 {
		t.Fatalf("refused requests wrote audit rows: %v", got)
	}
	if got := rig.get(t, c.ID); got.Body.Conversation.PermissionMode != PermissionModeAsk || len(pendingRequests(got)) != 1 {
		t.Fatalf("after refusals: mode %q, pending %+v, want ask with the prompt still held", got.Body.Conversation.PermissionMode, pendingRequests(got))
	}

	// Answer without Create: Auto on is refused (nothing released), Ask is allowed.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer))
	if code, _ := rig.setMode(t, c.ID, PermissionModeAuto); code != http.StatusForbidden {
		t.Fatalf("auto with Answer only = %d, want 403", code)
	}
	if code := rig.setProjectMode(t, PermissionModeAuto); code != http.StatusForbidden {
		t.Fatalf("default auto with Answer only = %d, want 403", code)
	}
	if got := pendingRequests(rig.get(t, c.ID)); len(got) != 1 {
		t.Fatalf("a refused Auto released the prompt: %+v", got)
	}
	if code, _ := rig.setMode(t, c.ID, PermissionModeAsk); code != http.StatusOK {
		t.Fatalf("ask with Answer only = %d, want 200", code)
	}
	if code := rig.setProjectMode(t, PermissionModeAsk); code != http.StatusOK {
		t.Fatalf("default ask with Answer only = %d, want 200", code)
	}
	if code, _ := rig.projectMode(t); code != http.StatusForbidden {
		t.Fatalf("read default without Read = %d, want 403", code)
	}

	// Both: Auto on works, and Answer alone then turns it off again.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesCreate, rulesRead))
	if code, _ := rig.setMode(t, c.ID, PermissionModeAuto); code != http.StatusOK {
		t.Fatalf("auto with both = %d, want 200", code)
	}
	if code, mode := rig.projectMode(t); code != http.StatusOK || mode != PermissionModeAsk {
		t.Fatalf("read default = %d %q", code, mode)
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer))
	if code, out := rig.setMode(t, c.ID, PermissionModeAsk); code != http.StatusOK || out.Body.PreviousMode != PermissionModeAuto {
		t.Fatalf("turning Auto off with Answer only = %d %+v, want 200 from auto", code, out.Body)
	}
}

// TestTurningAutoOnAllowsEveryPendingPrompt: with two prompts held, Auto
// allows both (the loop's re-read of the mode finds auto each time).
func TestTurningAutoOnAllowsEveryPendingPrompt(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run one")
	rig.waitPending(t, c.ID)
	if res := rig.send(t, c.ID, "run two"); res.Code != http.StatusAccepted {
		t.Fatalf("send = %d", res.Code)
	}
	waitUntil(t, "two prompts held", func() bool { return len(pendingRequests(rig.get(t, c.ID))) == 2 })
	code, out := rig.setMode(t, c.ID, PermissionModeAuto)
	if code != http.StatusOK || out.Body.AllowedPending != 2 {
		t.Fatalf("set auto = %d %+v, want both pending prompts allowed", code, out.Body)
	}
	if got := rig.answeredBy(t, c.ID, 2); len(got) != 2 || got[0] != autoResolution || got[1] != autoResolution {
		t.Fatalf("resolutions = %v, want two allowed by AUTO", got)
	}
}

// TestTurningAutoOffMidLoopStopsTheRest: autoAllowPending reads the mode
// again before each send after the first, so a prompt is not allowed once
// the session has gone back to Ask. Two prompts are held; the mode
// reads auto once and ask from then on, as if someone turned it off while the
// first was being sent.
func TestTurningAutoOffMidLoopStopsTheRest(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run one")
	rig.waitPending(t, c.ID)
	if res := rig.send(t, c.ID, "run two"); res.Code != http.StatusAccepted {
		t.Fatalf("send = %d", res.Code)
	}
	run := rig.api.runner.activeSession(c.ID)
	waitUntil(t, "two prompts held", func() bool {
		v, ok := run.liveView()
		n := 0
		if ok {
			for _, h := range heldCalls(v) {
				if h.kind == heldPermission && !h.answered {
					n++
				}
			}
		}
		return n == 2
	})
	rig.setModeInStore(t, c.ID, PermissionModeAuto)
	rig.db.mu.Lock()
	rig.db.askAfterReads = 1
	rig.db.mu.Unlock()
	if n := run.autoAllowPending(t.Context()); n != 1 {
		t.Fatalf("autoAllowPending allowed %d, want 1: the mode went back to ask before the second send", n)
	}
	v, _ := run.liveView()
	open := 0
	for _, h := range heldCalls(v) {
		if h.kind == heldPermission && !h.answered {
			open++
		}
	}
	if open != 1 {
		t.Fatalf("%d prompts still open, want the second one held", open)
	}
}

// TestPermissionModeRejectsAnUnknownMode: anything but ask or auto is 422 and
// changes nothing, and another project's session is 404.
func TestPermissionModeRejectsAnUnknownMode(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run ls")
	rig.waitPending(t, c.ID)
	for _, bad := range []string{"yolo", "", "AUTO"} {
		if code, _ := rig.setMode(t, c.ID, bad); code != http.StatusUnprocessableEntity {
			t.Fatalf("mode %q = %d, want 422", bad, code)
		}
		if code := rig.setProjectMode(t, bad); code != http.StatusUnprocessableEntity {
			t.Fatalf("default %q = %d, want 422", bad, code)
		}
	}
	other := convPath(ConversationPermissionModePath, rig.other, c.ID)
	rig.authz.set(grantsIn(rig.other, rulesCreate, promptAnswer))
	if rec := rig.do(t, http.MethodPut, other, `{"mode":"auto"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("another project's session = %d, want 404", rec.Code)
	}
	if got := rig.modeAudits(); len(got) != 0 {
		t.Fatalf("rejected requests wrote audit rows: %v", got)
	}
}

// TestPermissionModeChangesAreAudited: each change that alters the mode
// writes a permission_mode row naming who, the target and from and to; a
// repeat writes none; the project default is audited the same way.
func TestPermissionModeChangesAreAudited(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run ls")
	rig.waitPending(t, c.ID)
	rig.setMode(t, c.ID, PermissionModeAuto)
	rig.setMode(t, c.ID, PermissionModeAuto)
	rig.setMode(t, c.ID, PermissionModeAsk)
	rig.setProjectMode(t, PermissionModeAuto)
	rig.setProjectMode(t, PermissionModeAuto)
	rig.setProjectMode(t, PermissionModeAsk)
	user := testSub
	want := []string{
		user + "|permission_mode|set|conversation " + c.ID + ": ask -> auto",
		user + "|permission_mode|set|conversation " + c.ID + ": auto -> ask",
		user + "|permission_mode|set|project default: inherit -> auto",
		user + "|permission_mode|set|project default: auto -> ask",
	}
	if got := rig.modeAudits(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("audit rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestUnreadableModeAsks: a mode that cannot be read never allows a call:
// the prompt stays held for a person.
func TestUnreadableModeAsks(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run one")
	rig.waitPending(t, c.ID)
	rig.setMode(t, c.ID, PermissionModeAuto)
	rig.waitTurns(t, c.ID, 1)

	rig.db.mu.Lock()
	rig.db.failModes = true
	rig.db.mu.Unlock()
	rig.send(t, c.ID, "run two")
	run := rig.api.runner.activeSession(c.ID)
	waitUntil(t, "the call is held", func() bool {
		v, ok := run.liveView()
		if !ok {
			return false
		}
		for _, h := range heldCalls(v) {
			if h.kind == heldPermission && !h.answered {
				return true
			}
		}
		return false
	})
	time.Sleep(100 * time.Millisecond)
	if n := run.autoAllowPending(t.Context()); n != 0 {
		t.Fatalf("autoAllowPending with an unreadable mode allowed %d, want 0", n)
	}
	v, _ := run.liveView()
	open := 0
	for _, h := range heldCalls(v) {
		if h.kind == heldPermission && !h.answered {
			open++
		}
	}
	if open != 1 {
		t.Fatalf("%d prompts open, want the second call still held", open)
	}
}

// TestAutoModeSweepCatchesAChangeMadeElsewhere: the mode is written straight
// to the store, as a change on another server would be, with a prompt
// already held; the run's sweep allows it with no event and no route call.
func TestAutoModeSweepCatchesAChangeMadeElsewhere(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, nil)
	rig.api.runner.permissionModeSweepEvery = 20 * time.Millisecond
	c := rig.create(t, "run ls")
	rig.waitPending(t, c.ID)
	rig.setModeInStore(t, c.ID, PermissionModeAuto)
	rig.waitTurns(t, c.ID, 1)
	if got := rig.answeredBy(t, c.ID, 1); len(got) != 1 || got[0] != autoResolution {
		t.Fatalf("resolutions = %v, want the sweep to have allowed it as AUTO", got)
	}
}

// TestAutoModeNeverAnswersAQuestion: an agent's question is not a
// permission prompt, so Auto leaves it for a person.
func TestAutoModeNeverAnswersAQuestion(t *testing.T) {
	t.Parallel()
	rig := newPermissionRig(t, map[string]string{"FAKE_SCRIPT": "question"})
	rig.api.runner.permissionModeSweepEvery = 20 * time.Millisecond
	rig.api.runner.heldTimeout = time.Hour
	if code := rig.setProjectMode(t, PermissionModeAuto); code != http.StatusOK {
		t.Fatalf("default = %d", code)
	}
	c := rig.create(t, "ask")
	rig.waitQuestion(t, c.ID)
	time.Sleep(150 * time.Millisecond)
	if got := pendingQuestions(rig.get(t, c.ID)); len(got) != 1 || got[0].Answered {
		t.Fatalf("questions = %+v, want the question still held in Auto mode", got)
	}
}

// TestAutoModeOfASessionWithoutARunIsStored: a session that is not
// in flight takes the mode (it applies at its next launch) and reads it back.
func TestAutoModeOfASessionWithoutARunIsStored(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithActivityAccess(ActivityAccess{Authorizer: rig.authz})
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	if code := rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, c.ID), "").Code; code != http.StatusOK {
		t.Fatalf("stop = %d", code)
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesCreate))
	if code, out := rig.setMode(t, c.ID, PermissionModeAuto); code != http.StatusOK || out.Body.AllowedPending != 0 {
		t.Fatalf("set = %d %+v, want 200 with nothing to release", code, out.Body)
	}
	if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAuto {
		t.Fatalf("mode read back = %q, want auto", got)
	}
}

// setModeInStore writes a session's mode straight to the store, as a
// change made on another server would be.
func (rig *convAPIRig) setModeInStore(t *testing.T, id, mode string) {
	t.Helper()
	var cid pgtype.UUID
	if err := cid.Scan(id); err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	if rig.db.modes == nil {
		rig.db.modes = map[pgtype.UUID]sqlc.SessionPermissionMode{}
	}
	rig.db.modes[cid] = sqlc.SessionPermissionMode{SessionID: cid, Mode: mode, PreviousMode: "ask", SetBy: "elsewhere"}
}

// TestAutoModeLeavesAnMCPToolHeld (IMM-2676): an MCP tool acts as the person
// who connected the server, so Auto does not allow it: it stays held for a
// person, and a Bash call in the same mode is still allowed.
func TestAutoModeLeavesAnMCPToolHeld(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "mcp mcp__monarch__x")
	req := rig.waitPending(t, c.ID)
	if req.ToolName != "mcp__monarch__x" {
		t.Fatalf("held tool = %q, want mcp__monarch__x", req.ToolName)
	}
	code, out := rig.setMode(t, c.ID, PermissionModeAuto)
	if code != http.StatusOK || out.Body.AllowedPending != 0 {
		t.Fatalf("set auto = %d %+v, want 200 with nothing allowed", code, out.Body)
	}
	run := rig.api.runner.activeSession(c.ID)
	if n := run.autoAllowPending(t.Context()); n != 0 {
		t.Fatalf("autoAllowPending allowed %d, want the MCP call held", n)
	}
	if got := pendingRequests(rig.get(t, c.ID)); len(got) != 1 || got[0].RequestID != req.RequestID {
		t.Fatalf("pending = %+v, want the MCP call still held", got)
	}
	// Answered by a person it runs, and the answer is not a mode's.
	if code := rig.answer(t, c.ID, req.RequestID, map[string]any{"allow": true}); code != http.StatusOK {
		t.Fatalf("answer = %d", code)
	}
	waitUntil(t, "the held call to close", func() bool { return len(pendingRequests(rig.get(t, c.ID))) == 0 })

	// A Bash call in Auto is still allowed at once.
	rig.send(t, c.ID, "run ls")
	rig.waitLastMessage(t, c.ID, "ran ls")
	if got := pendingRequests(rig.get(t, c.ID)); len(got) != 0 {
		t.Fatalf("pending = %+v, want the Bash call allowed", got)
	}
	var autos int
	for _, r := range rig.answeredBy(t, c.ID, 2) {
		if r == autoResolution {
			autos++
		}
	}
	if autos != 1 {
		t.Fatalf("resolutions = %v, want exactly the Bash call allowed by AUTO", rig.answeredBy(t, c.ID, 2))
	}
}
