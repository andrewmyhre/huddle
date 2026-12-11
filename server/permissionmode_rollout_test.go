package server

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// IMM-2635: a relaunch after an API rollout keeps the permission mode; every
// other relaunch still resets to Ask (permissionmode_reset_test.go).

// rollOut turns session id, whose harness has stopped, into what a
// deploy leaves: the row is running as the old pod last wrote it, and the new
// pod's startup Sweep then marks it interrupted with its recorded cause.
func (rig *convAPIRig) rollOut(t *testing.T, id string) {
	t.Helper()
	rig.waitHarnessGone(t, id)
	var cid pgtype.UUID
	if err := cid.Scan(id); err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	c := rig.db.convs[cid]
	c.Status = SessionRunning
	rig.db.convs[cid] = c
	rig.db.mu.Unlock()
	if err := rig.api.runner.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	row := rig.storedRow(id)
	if row.Status != SessionInterrupted || !endedByRollout(row.Summary) {
		t.Fatalf("after the sweep: status %q summary %s, want interrupted with end_reason rollout", row.Status, row.Summary)
	}
}

// endReasonInStore overwrites the stored summary's end_reason, as the run
// that ended the harness would have written it.
func (rig *convAPIRig) endReasonInStore(t *testing.T, id, reason string) {
	t.Helper()
	var cid pgtype.UUID
	if err := cid.Scan(id); err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	c := rig.db.convs[cid]
	c.Summary, _ = json.Marshal(map[string]any{"end_reason": reason})
	rig.db.convs[cid] = c
}

// TestRolloutRelaunchKeepsAuto: a deploy's sweep interrupts a session in
// Auto; the next message relaunches it still in Auto, the new harness's call
// allowed by AUTO with nothing held and no audit row written for a reset.
func TestRolloutRelaunchKeepsAuto(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run ls")
	rig.waitPending(t, c.ID)
	rig.setMode(t, c.ID, PermissionModeAuto)
	rig.waitTurns(t, c.ID, 1)
	rig.rollOut(t, c.ID)
	audits := len(rig.modeAudits())

	if res := rig.send(t, c.ID, "run pwd"); res.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", res.Code, res.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAuto {
		t.Fatalf("mode after the rollout relaunch = %q, want auto", got)
	}
	if got := rig.answeredBy(t, c.ID, 2); got[1] != autoResolution {
		t.Fatalf("resolutions = %v, want the relaunched call allowed by AUTO", got)
	}
	if got := len(rig.modeAudits()); got != audits {
		t.Fatalf("a rollout relaunch wrote %d audit rows, want none", got-audits)
	}
}

// TestRolloutRelaunchKeepsAcceptEdits: the same for Auto-accept edits.
func TestRolloutRelaunchKeepsAcceptEdits(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run ls")
	rig.waitPending(t, c.ID)
	rig.setMode(t, c.ID, PermissionModeAcceptEdits)
	rig.answer(t, c.ID, rig.waitPending(t, c.ID).RequestID, map[string]any{"allow": true})
	rig.waitTurns(t, c.ID, 1)
	rig.rollOut(t, c.ID)
	rig.send(t, c.ID, "run pwd")
	rig.waitPending(t, c.ID)
	if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAcceptEdits {
		t.Fatalf("mode after the rollout relaunch = %q, want accept_edits", got)
	}
}

// TestNonRolloutEndingsStillResetToAsk: an interrupted or idle session
// whose recorded cause is anything but a rollout resets on relaunch. Each
// row's reason is what the run that ended the harness writes: an idle
// timeout, a lost harness, a person's stop, and no reason at all
// (a summary written before any ending).
func TestNonRolloutEndingsStillResetToAsk(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"idle_timeout", SessionEndLost, LabEndStopped, ""} {
		t.Run("end_reason="+reason, func(t *testing.T) {
			t.Parallel()
			rig := newModeRig(t)
			c := rig.create(t, "run ls")
			rig.waitPending(t, c.ID)
			rig.setMode(t, c.ID, PermissionModeAuto)
			rig.waitTurns(t, c.ID, 1)
			rig.waitHarnessGone(t, c.ID)
			rig.endReasonInStore(t, c.ID, reason)
			rig.send(t, c.ID, "run pwd")
			rig.waitPending(t, c.ID)
			if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAsk {
				t.Fatalf("mode after a relaunch following %q = %q, want ask", reason, got)
			}
		})
	}
}

// TestStopAndResumeAfterARolloutResetsToAsk: a person who stops a swept
// session and reopens it ends the rollout's claim on the mode: the stop
// writes its own end reason and the reopen clears it, so the relaunch resets.
func TestStopAndResumeAfterARolloutResetsToAsk(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run ls")
	rig.waitPending(t, c.ID)
	rig.setMode(t, c.ID, PermissionModeAuto)
	rig.waitTurns(t, c.ID, 1)
	rig.rollOut(t, c.ID)
	if rec := rig.stopConv(t, c.ID); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.resumeConv(t, c.ID); rec.Code != http.StatusOK {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	if endedByRollout(rig.storedRow(c.ID).Summary) {
		t.Fatalf("summary %s still names a rollout after stop and resume", rig.storedRow(c.ID).Summary)
	}
	rig.send(t, c.ID, "run pwd")
	rig.waitPending(t, c.ID)
	if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAsk {
		t.Fatalf("mode after stop, resume and a message = %q, want ask", got)
	}
}

// TestTokenSessionStaysAskAcrossARollout: a project token's session
// never had Auto, and a rollout relaunch keeps Ask rather than inventing a
// mode; its first call after the relaunch is still held.
func TestTokenSessionStaysAskAcrossARollout(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	if code := rig.setProjectMode(t, PermissionModeAuto); code != http.StatusOK {
		t.Fatalf("set default = %d", code)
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
	rig.answer(t, id, rig.waitPending(t, id).RequestID, map[string]any{"allow": true})
	rig.waitTurns(t, id, 1)
	rig.rollOut(t, id)
	rig.send(t, id, "run pwd")
	rig.waitPending(t, id)
	if got := rig.get(t, id).Body.Conversation.PermissionMode; got != PermissionModeAsk {
		t.Fatalf("a token session after a rollout relaunch = %q, want ask", got)
	}
}

// TestRolloutKeepFailsClosedOnAnUnreadableSummary: a summary that is absent
// or does not parse names no rollout, so the mode resets.
func TestRolloutKeepFailsClosedOnAnUnreadableSummary(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]string{
		"nil": "", "garbage": "{not json", "empty object": "{}",
		"other reason": `{"end_reason":"idle_timeout"}`, "rollout": `{"end_reason":"rollout"}`,
	} {
		want := name == "rollout"
		if got := endedByRollout([]byte(in)); got != want {
			t.Errorf("endedByRollout(%s) = %v, want %v", name, got, want)
		}
	}
}

// TestShutdownNamesARollout: the server's own shutdown ends a session
// with end_reason rollout, mid-turn (interrupted) and between turns (idle),
// so a graceful old pod leaves the same record the sweep does.
func TestShutdownNamesARollout(t *testing.T) {
	t.Parallel()
	for name, plan := range map[string]*sessionPlan{
		"between turns": {},
		"mid-turn":      {hang: map[int]bool{1: true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newConvRig(t, plan)
			r := rig.start(t, "hi")
			if name == "mid-turn" {
				rig.waitTurnStarted(t)
			} else {
				rig.waitCompleted(t, 1)
			}
			rig.cancel()
			waitDone(t, r)
			rig.store.mu.Lock()
			last := rig.store.statuses[len(rig.store.statuses)-1]
			rig.store.mu.Unlock()
			if !endedByRollout(last.Summary) {
				t.Fatalf("final summary %s, want end_reason rollout", last.Summary)
			}
		})
	}
}

// TestRolloutRelaunchThatNeverHellosKeepsTheCause: a relaunch that kept the
// mode and whose harness ends before Hello puts the session back as the
// sweep left it, so the retry keeps the mode as well.
func TestRolloutRelaunchThatNeverHellosKeepsTheCause(t *testing.T) {
	t.Parallel()
	c := newSessionRunner(&fakeConvStore{}, nil)
	r := &sessionRun{c: c, keepReason: SessionEndRollout, started: time.Now()}
	r.counter = newLabCounter()
	if got := string(r.summaryJSONLocked()); !endedByRollout([]byte(got)) {
		t.Fatalf("summary of a never-Hello rollout relaunch = %s, want end_reason rollout", got)
	}
	r.helloed = true
	if endedByRollout(r.summaryJSONLocked()) {
		t.Fatal("a relaunch that said Hello keeps no rollout cause: its own ending speaks")
	}
	r.helloed, r.keepReason = false, ""
	if endedByRollout(r.summaryJSONLocked()) {
		t.Fatal("a relaunch that kept nothing names no rollout")
	}
}

// TestInfraKillRelaunchKeepsAuto (IMM-3202): a session the cluster killed
// (evicted, or OOM-killed) resumes with the mode it had, as after a restart.
func TestInfraKillRelaunchKeepsAuto(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{SessionEndInfraKilled, SessionEndOutOfMemory} {
		t.Run("end_reason="+reason, func(t *testing.T) {
			t.Parallel()
			rig := newModeRig(t)
			c := rig.create(t, "run ls")
			rig.waitPending(t, c.ID)
			rig.setMode(t, c.ID, PermissionModeAuto)
			rig.waitTurns(t, c.ID, 1)
			rig.waitHarnessGone(t, c.ID)
			rig.endReasonInStore(t, c.ID, reason)
			rig.send(t, c.ID, "run pwd")
			rig.waitTurns(t, c.ID, 2)
			if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAuto {
				t.Fatalf("mode after a relaunch following %q = %q, want auto", reason, got)
			}
		})
	}
}
