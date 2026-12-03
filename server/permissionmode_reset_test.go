package server

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// IMM-2591 items 2 and 3, which IMM-2622 keeps: no Auto for a token-created
// session, and a reset to Ask on relaunch.

// TestTokenCreatedSessionDoesNotInheritAuto: the project default is
// Auto; a person's session starts in Auto and a project token's in Ask,
// its first call held.
func TestTokenCreatedSessionDoesNotInheritAuto(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	if code := rig.setProjectMode(t, PermissionModeAuto); code != http.StatusOK {
		t.Fatalf("set default = %d", code)
	}
	person := rig.create(t, "run ls")
	rig.waitTurns(t, person.ID, 1)
	if got := rig.get(t, person.ID).Body.Conversation.PermissionMode; got != PermissionModeAuto {
		t.Fatalf("a person's session = %q, want auto (the default stays for people)", got)
	}

	auth := "Bearer " + rig.mint(t, rig.project, "ci-bot")
	rec := rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "run ls"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create with token = %d: %s", rec.Code, rec.Body)
	}
	var created ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &created.Body); err != nil {
		t.Fatal(err)
	}
	id := created.Body.Conversation.ID
	rig.waitPending(t, id)
	if got := rig.get(t, id).Body.Conversation.PermissionMode; got != PermissionModeAsk {
		t.Fatalf("a token's session = %q, want ask", got)
	}
}

// waitHarnessGone ends session id between turns (IMM-2638: nothing
// stops an idle harness by itself now), so the next message relaunches one,
// and waits for its run to be gone.
func (rig *convAPIRig) waitHarnessGone(t *testing.T, id string) {
	t.Helper()
	waitUntil(t, "the run is live", func() bool { return rig.api.runner.activeSession(id) != nil })
	endBetweenTurns(t, rig.api.runner.activeSession(id))
	waitUntil(t, "the idle harness to stop", func() bool { return rig.api.runner.activeSession(id) == nil })
}

// TestRelaunchResetsAutoToAsk: after the harness ends between turns, a
// message relaunches it and the session comes back in Ask with an
// audit row by "relaunch"; before that (the idle stop alone) the mode is as
// it was, and a session already in Ask writes no audit row.
func TestRelaunchResetsAutoToAsk(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run ls")
	rig.waitPending(t, c.ID)
	rig.setMode(t, c.ID, PermissionModeAuto)
	rig.waitTurns(t, c.ID, 1)
	rig.waitHarnessGone(t, c.ID)
	if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAuto {
		t.Fatalf("mode after the idle stop = %q, want auto: the stop alone does not reset it", got)
	}

	if res := rig.send(t, c.ID, "run pwd"); res.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", res.Code, res.Body)
	}
	rig.waitPending(t, c.ID)
	if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAsk {
		t.Fatalf("mode after the relaunch = %q, want ask", got)
	}
	if n := rig.api.runner.activeSession(c.ID).autoAllowPending(t.Context()); n != 0 {
		t.Fatalf("autoAllowPending allowed %d after the relaunch, want the call held", n)
	}
	audits := rig.modeAudits()
	want := "relaunch|permission_mode|set|conversation " + c.ID + ": auto -> ask"
	if len(audits) != 2 || audits[1] != want {
		t.Fatalf("audits = %v, want the Auto change then %q", audits, want)
	}

	// A session in Ask stays in Ask and writes no audit row.
	d := rig.create(t, "run ls")
	rig.answer(t, d.ID, rig.waitPending(t, d.ID).RequestID, map[string]any{"allow": true})
	rig.waitTurns(t, d.ID, 1)
	rig.waitHarnessGone(t, d.ID)
	before := len(rig.modeAudits())
	rig.send(t, d.ID, "run pwd")
	rig.waitPending(t, d.ID)
	if got := len(rig.modeAudits()); got != before {
		t.Fatalf("a relaunch of an Ask session wrote %d audit rows, want none", got-before)
	}
}

// TestAMessageToALiveIdleHarnessIsNotARelaunch: within the idle window the
// harness is still the one Auto was chosen for, so the mode stays.
func TestAMessageToALiveIdleHarnessIsNotARelaunch(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run ls")
	rig.waitPending(t, c.ID)
	rig.setMode(t, c.ID, PermissionModeAuto)
	rig.waitTurns(t, c.ID, 1)
	rig.send(t, c.ID, "run pwd")
	rig.waitTurns(t, c.ID, 2)
	if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAuto {
		t.Fatalf("mode = %q, want auto", got)
	}
	if got := rig.answeredBy(t, c.ID, 2); got[1] != autoResolution {
		t.Fatalf("resolutions = %v, want the follow-up allowed by AUTO", got)
	}
}

// TestRelaunchFailsClosedWhenTheModeCannotBeReset: if the store cannot take
// the reset the relaunch is refused and the session stays resumable, so
// it never relaunches still in Auto.
func TestRelaunchFailsClosedWhenTheModeCannotBeReset(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run ls")
	rig.waitPending(t, c.ID)
	rig.setMode(t, c.ID, PermissionModeAuto)
	rig.waitTurns(t, c.ID, 1)
	rig.waitHarnessGone(t, c.ID)

	rig.db.mu.Lock()
	rig.db.failModes = true
	rig.db.mu.Unlock()
	// The send is accepted and queued; its relaunch is retried, and every
	// attempt is refused while the reset cannot be written.
	rig.send(t, c.ID, "run pwd")
	time.Sleep(300 * time.Millisecond)
	if rig.api.runner.activeSession(c.ID) != nil {
		t.Fatal("the session relaunched although its mode could not be reset")
	}
	if got := rig.storedRow(c.ID).Status; got != SessionIdle {
		t.Fatalf("status = %q, want idle (unclaimed)", got)
	}
}
