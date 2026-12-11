package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// IMM-2641: Restart a session so its next launch reads the current secrets
// and settings. The permission mode is kept by a recorded cause (end_reason
// restart), the way IMM-2635 keeps it across a rollout.

// restartConv is POST .../restart, waited for like stopConv.
func (rig *convAPIRig) restartConv(t *testing.T, id string) *httptest.ResponseRecorder {
	t.Helper()
	ch := make(chan *httptest.ResponseRecorder, 1)
	go func() { ch <- rig.do(t, http.MethodPost, convPath(ConversationRestartPath, rig.project, id), "") }()
	select {
	case rec := <-ch:
		return rec
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatalf("restart of %s did not answer within 5s", id)
		return nil
	}
}

// wantRestarted checks a 200 restart answer: idle, end reason restart, no run.
func wantRestarted(t *testing.T, rig *convAPIRig, rec *httptest.ResponseRecorder, id string) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("restart = %d, want 200: %s", rec.Code, rec.Body)
	}
	var out ConversationOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	if c := out.Body.Conversation; c.Status != SessionIdle || c.Summary == nil || c.Summary.EndReason != SessionEndRestart {
		t.Errorf("answered %+v summary %+v, want idle with end_reason restart", c, c.Summary)
	}
	if got := keepsPermissionMode(rig.storedRow(id).Summary); got != SessionEndRestart {
		t.Errorf("stored summary %s, want end_reason restart", rig.storedRow(id).Summary)
	}
	if rig.api.runner.activeSession(id) != nil {
		t.Errorf("a run is still active after the restart")
	}
}

// TestRestartKeepsAutoAcrossTheRelaunch: a session in Auto is restarted;
// the next message relaunches it still in Auto, its call allowed by AUTO,
// with no reset audit row.
func TestRestartKeepsAutoAcrossTheRelaunch(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run ls")
	rig.waitPending(t, c.ID)
	rig.setMode(t, c.ID, PermissionModeAuto)
	rig.waitTurns(t, c.ID, 1)
	audits := len(rig.modeAudits())

	wantRestarted(t, rig, rig.restartConv(t, c.ID), c.ID)
	if res := rig.send(t, c.ID, "run pwd"); res.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", res.Code, res.Body)
	}
	// Read before the launch is waited for: the reset, if there were one, is
	// written before the send answers.
	if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAuto {
		t.Fatalf("mode after the restart relaunch = %q, want auto", got)
	}
	rig.waitTurns(t, c.ID, 2)
	if got := rig.answeredBy(t, c.ID, 2); got[1] != autoResolution {
		t.Fatalf("resolutions = %v, want the relaunched call allowed by AUTO", got)
	}
	if got := len(rig.modeAudits()); got != audits {
		t.Fatalf("a restart relaunch wrote %d audit rows, want none", got-audits)
	}
}

// TestRestartMidTurnEndsTheTurnAndKeepsAuto: restarted while a call is held
// (a turn running), it ends the turn, answers idle and still keeps Auto.
func TestRestartMidTurnEndsTheTurnAndKeepsAuto(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run ls")
	rig.waitPending(t, c.ID)
	if code, _ := rig.setMode(t, c.ID, PermissionModeAuto); code != http.StatusOK {
		t.Fatalf("set mode = %d", code)
	}
	rig.waitTurns(t, c.ID, 1)
	rig.send(t, c.ID, "run pwd")
	// The second turn is running or done; either way the restart ends the harness.
	wantRestarted(t, rig, rig.restartConv(t, c.ID), c.ID)
	if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAuto {
		t.Fatalf("mode after a mid-turn restart = %q, want auto", got)
	}
}

// TestRestartOfATokenSessionStaysAsk: a project token's session is
// never in Auto, and a restart relaunch keeps whatever it had, Ask, so its
// first call is held.
func TestRestartOfATokenSessionStaysAsk(t *testing.T) {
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
	wantRestarted(t, rig, rig.restartConv(t, id), id)
	rig.send(t, id, "run pwd")
	rig.waitPending(t, id)
	if got := rig.get(t, id).Body.Conversation.PermissionMode; got != PermissionModeAsk {
		t.Fatalf("a token session after a restart = %q, want ask", got)
	}
}

// TestStopThenResumeStillResetsAfterARestart: the restart's claim on the mode
// ends with the next launch's own record. A person who stops the restarted
// session and reopens it relaunches in Ask.
func TestStopThenResumeStillResetsAfterARestart(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "run ls")
	rig.waitPending(t, c.ID)
	rig.setMode(t, c.ID, PermissionModeAuto)
	rig.waitTurns(t, c.ID, 1)
	wantRestarted(t, rig, rig.restartConv(t, c.ID), c.ID)
	if rec := rig.stopConv(t, c.ID); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.resumeConv(t, c.ID); rec.Code != http.StatusOK {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.send(t, c.ID, "run pwd")
	rig.waitPending(t, c.ID)
	if got := rig.get(t, c.ID).Body.Conversation.PermissionMode; got != PermissionModeAsk {
		t.Fatalf("mode after restart, stop, resume and a message = %q, want ask", got)
	}
}

// TestRestartRelaunchReadsTheCurrentSecrets: the relaunch after a restart
// opens the project's secrets as they are then, so a secret added since the
// first launch is in the new harness's env and the old one is not.
func TestRestartRelaunchReadsTheCurrentSecrets(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	opener := &secretOpener{env: map[string]string{"TV_URL": secretValue}}
	rig.api.WithProjectSecrets(opener.open)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	if env := rig.launcher.all()[0].spec.Env; env["TV_URL"] == "" || env["NEW_KEY"] != "" {
		t.Fatalf("first launch env: TV_URL set %v, NEW_KEY set %v", env["TV_URL"] != "", env["NEW_KEY"] != "")
	}

	opener.set(map[string]string{"TV_URL": secretValue, "NEW_KEY": "added-after-launch"}, nil)
	wantRestarted(t, rig, rig.restartConv(t, c.ID), c.ID)
	if n := len(rig.launcher.all()); n != 1 {
		t.Fatalf("%d harnesses after the restart, want the launch left to the next message", n)
	}
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	sessions := rig.launcher.all()
	if len(sessions) != 2 {
		t.Fatalf("launched %d harnesses, want 2", len(sessions))
	}
	if got := sessions[1].spec.Env["NEW_KEY"]; got != "added-after-launch" {
		t.Errorf("relaunch env NEW_KEY = %q, want the secret added after the first launch", got)
	}
	if got := sessions[1].spec.Env[ProjectSecretNamesEnv]; got != "NEW_KEY,TV_URL" {
		t.Errorf("%s = %q, want NEW_KEY,TV_URL", ProjectSecretNamesEnv, got)
	}
}

// TestRestartRefusals: a single-reply session is refused and left as it
// was (not stopped), and one a person already stopped answers 409 (Resume
// reopens it, Restart does not).
func TestRestartRefusals(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	var cid pgtype.UUID
	_ = cid.Scan(c.ID)
	rig.db.mu.Lock()
	row := rig.db.convs[cid]
	row.SingleReply = true
	rig.db.convs[cid] = row
	rig.db.mu.Unlock()
	if rec := rig.restartConv(t, c.ID); rec.Code != http.StatusConflict {
		t.Fatalf("restart of a single-reply session = %d, want 409: %s", rec.Code, rec.Body)
	}
	if rig.api.runner.activeSession(c.ID) == nil || rig.storedRow(c.ID).Status == SessionStopped {
		t.Fatalf("a refused restart stopped the single-reply session (stored %q)", rig.storedRow(c.ID).Status)
	}
	rig.db.mu.Lock()
	row.SingleReply = false
	rig.db.convs[cid] = row
	rig.db.mu.Unlock()

	if rec := rig.stopConv(t, c.ID); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d", rec.Code)
	}
	if rec := rig.restartConv(t, c.ID); rec.Code != http.StatusConflict {
		t.Fatalf("restart of a stopped session = %d, want 409: %s", rec.Code, rec.Body)
	}
	if got := rig.storedRow(c.ID).Status; got != SessionStopped {
		t.Fatalf("a refused restart left the stopped session %q", got)
	}
}

// TestSettingsChangedHint: the session read says settings_changed only
// while its harness runs here and a change was recorded after the launch.
func TestSettingsChangedHint(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	set := func(at time.Time) {
		rig.db.mu.Lock()
		rig.db.settingsChangedAt = at
		rig.db.mu.Unlock()
	}
	hint := func() bool { return rig.get(t, c.ID).Body.Conversation.SettingsChanged }

	if hint() {
		t.Fatal("hint shown with no change ever recorded")
	}
	set(time.Now().Add(-time.Hour))
	if hint() {
		t.Fatal("hint shown for a change from before the launch")
	}
	set(time.Now().Add(time.Hour))
	if !hint() {
		t.Fatal("no hint after a change since the launch")
	}
	// No harness here: the next launch reads everything as it is.
	wantRestarted(t, rig, rig.restartConv(t, c.ID), c.ID)
	if hint() {
		t.Fatal("hint shown for a session with no harness running")
	}
}

// TestKeepsPermissionModeReasons: only a recorded rollout, restart, infra kill or OOM keeps the mode.
func TestKeepsPermissionModeReasons(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"": "", "{not json": "", "{}": "", `{"end_reason":"stopped"}`: "", `{"end_reason":"lost"}`: "",
		`{"end_reason":"rollout"}`: SessionEndRollout, `{"end_reason":"restart"}`: SessionEndRestart,
		`{"end_reason":"infra_killed"}`: SessionEndInfraKilled, `{"end_reason":"out_of_memory"}`: SessionEndOutOfMemory,
	} {
		if got := keepsPermissionMode([]byte(in)); got != want {
			t.Errorf("keepsPermissionMode(%q) = %q, want %q", in, got, want)
		}
	}
}
