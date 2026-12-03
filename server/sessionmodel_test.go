package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-2716: change a session's model. memConvDB.ChangeSessionModel has the
// semantics of db/query/sessions.sql ChangeSessionModel: fenced on the
// generation and on the choice the caller read, only a session with no
// harness is touched, and an audit row is written with the change.

func (m *memConvDB) ChangeSessionModel(_ context.Context, a sqlc.ChangeSessionModelParams) (sqlc.ChangeSessionModelRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.convs[a.ID]
	switch {
	case !ok, c.Generation != a.Generation, c.ProviderID != a.OldProviderID, c.Model != a.OldModel, c.SubscriptionID.Valid:
		return sqlc.ChangeSessionModelRow{}, pgx.ErrNoRows
	case c.Status != SessionIdle && c.Status != SessionInterrupted && c.Status != SessionStopped:
		return sqlc.ChangeSessionModelRow{}, pgx.ErrNoRows
	}
	c.ProviderID, c.ProviderName, c.Model, c.SubscriptionID = a.ProviderID, a.ProviderName, a.Model, a.SubscriptionID
	m.convs[a.ID] = c
	m.modelAudits = append(m.modelAudits, sqlc.InsertProjectAuditEventParams{ID: a.AuditID, ProjectID: c.ProjectID, Actor: a.ChangedBy,
		Kind: "session_model", Action: "set", Subject: "session " + uuidString(c.ID) + ": " + a.OldLabel + " to " + c.ProviderName + "/" + c.Model})
	return sqlc.ChangeSessionModelRow(c), nil
}

func (rig *convAPIRig) modelAuditSubjects() []string {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	var out []string
	for _, a := range rig.db.modelAudits {
		out = append(out, a.Actor+"|"+a.Kind+"|"+a.Action+"|"+a.Subject)
	}
	return out
}

// changeModel is PUT .../model.
func (rig *convAPIRig) changeModel(t *testing.T, id, provider, model string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"provider_id": provider, "model": model})
	return rig.do(t, http.MethodPut, convPath(ConversationModelPath, rig.project, id), string(b))
}

// modelNotices are the model_changed notice texts stored for session id.
func (rig *convAPIRig) modelNotices(t *testing.T, id string) []string {
	t.Helper()
	var out []string
	for _, e := range rig.eventsAs(t, "", id) {
		if e.Kind != noticeEventKind {
			continue
		}
		b, _ := json.Marshal(e.Event)
		var body map[string]SessionNotice
		if json.Unmarshal(b, &body) == nil && body["notice"].Code == NoticeModelChanged {
			out = append(out, body["notice"].Text)
		}
	}
	return out
}

// TestChangeModelRestartsARunningSessionWithItsHistory: a session with a
// harness up is restarted by the change, the relaunch carries the same SDK
// session id (the transcript the harness resumes) and the new model, within
// the provider and then across providers, the permission mode is kept by
// the recorded end_reason, and the change is audited and noticed.
func TestChangeModelRestartsARunningSessionWithItsHistory(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "my name is Ada")
	rig.waitTurns(t, c.ID, 1)
	first := rig.launcher.all()[0]

	rec := rig.changeModel(t, c.ID, "", "claude-other")
	if rec.Code != http.StatusOK {
		t.Fatalf("change = %d: %s", rec.Code, rec.Body)
	}
	var out ConversationOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	if got := out.Body.Conversation; got.Model != "claude-other" || got.Status != SessionIdle {
		t.Fatalf("answered model %q status %q, want claude-other idle", got.Model, got.Status)
	}
	if rig.api.runner.activeSession(c.ID) != nil {
		t.Fatal("a run is still active after the change")
	}
	first.mu.Lock()
	stops := first.stops
	first.mu.Unlock()
	if stops == 0 {
		t.Error("the first harness was not stopped")
	}
	if row := rig.storedRow(c.ID); row.Model != "claude-other" || keepsPermissionMode(row.Summary) != SessionEndRestart {
		t.Fatalf("stored model %q summary %s, want claude-other with end_reason restart", row.Model, row.Summary)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Fatalf("%d harnesses after the change, want the launch left to the next message", n)
	}

	// The next message relaunches on the new model and the same SDK session.
	if rec := rig.send(t, c.ID, "what is my name?"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	second := rig.launcher.all()[1]
	if got := second.spec.Env["HUDDLE_MODEL"]; got != "claude-other" {
		t.Errorf("relaunch model %q, want claude-other", got)
	}
	if a, b := first.spec.Env[SessionIDEnv], second.spec.Env[SessionIDEnv]; a == "" || a != b {
		t.Errorf("SDK session id %q then %q: the relaunch must resume the same one", a, b)
	}

	// Across providers.
	if rec := rig.changeModel(t, c.ID, rig.second, "claude-test"); rec.Code != http.StatusOK {
		t.Fatalf("change provider = %d: %s", rec.Code, rec.Body)
	}
	if row := rig.storedRow(c.ID); uuidString(row.ProviderID) != rig.second || row.ProviderName != "Second" || row.Model != "claude-test" {
		t.Fatalf("stored %s %s %s, want the second provider on claude-test", uuidString(row.ProviderID), row.ProviderName, row.Model)
	}
	if rec := rig.send(t, c.ID, "and now?"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 3)
	third := rig.launcher.all()[2]
	if third.spec.Env["HUDDLE_MODEL"] != "claude-test" || third.spec.Env[SessionIDEnv] != first.spec.Env[SessionIDEnv] {
		t.Errorf("cross-provider relaunch env model %q session %q", third.spec.Env["HUDDLE_MODEL"], third.spec.Env[SessionIDEnv])
	}

	audits := rig.modelAuditSubjects()
	if len(audits) != 2 || !strings.HasPrefix(audits[0], testSub+"|session_model|set|session "+c.ID+": "+"Claude/claude-test to Claude/claude-other") ||
		!strings.HasSuffix(audits[1], "Claude/claude-other to Second/claude-test") {
		t.Fatalf("audit rows = %v", audits)
	}
	var notices []string
	waitUntil(t, "both notices stored", func() bool {
		notices = rig.modelNotices(t, c.ID)
		return len(notices) == 2
	})
	if notices[0] != "Model changed from Claude/claude-test to Claude/claude-other" {
		t.Errorf("notice = %q", notices[0])
	}
}

// TestChangeModelOfAStoppedSessionOnlyStoresIt: a stopped session stays
// stopped and launches nothing; the choice applies when it is resumed.
func TestChangeModelOfAStoppedSessionOnlyStoresIt(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	if rec := rig.stopConv(t, c.ID); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d", rec.Code)
	}
	if rec := rig.changeModel(t, c.ID, "", "claude-other"); rec.Code != http.StatusOK {
		t.Fatalf("change = %d: %s", rec.Code, rec.Body)
	}
	row := rig.storedRow(c.ID)
	if row.Status != SessionStopped || row.Model != "claude-other" {
		t.Fatalf("stored %q on %q, want stopped on claude-other", row.Status, row.Model)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Fatalf("%d harnesses, want none launched by the change", n)
	}
	if rec := rig.resumeConv(t, c.ID); rec.Code != http.StatusOK {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	if got := rig.launcher.all()[1].spec.Env["HUDDLE_MODEL"]; got != "claude-other" {
		t.Errorf("resumed on %q, want claude-other", got)
	}
}

// TestChangeModelOfAnIdleSessionStoresItWithoutStopping: a session whose
// harness already ended idle is not stopped by the change.
func TestChangeModelOfAnIdleSessionStoresItWithoutStopping(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	if rec := rig.changeModel(t, c.ID, "", "claude-other"); rec.Code != http.StatusOK {
		t.Fatalf("change = %d: %s", rec.Code, rec.Body)
	}
	if row := rig.storedRow(c.ID); row.Status != SessionIdle || row.Model != "claude-other" {
		t.Fatalf("stored %q on %q, want idle on claude-other", row.Status, row.Model)
	}
}

// TestChangeModelRefusals: a choice the project may not use is 422 and
// leaves a running session running; the rights are Stop's; a repeat
// changes and audits nothing; a single-reply or failed session is 409.
func TestChangeModelRefusals(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	for name, body := range map[string][2]string{
		"unknown model":    {"", "claude-nope"},
		"unknown provider": {"00000000-0000-4000-8000-000000000042", "claude-test"},
		"neither":          {"", ""},
		"provider alone":   {rig.second, ""},
	} {
		if rec := rig.changeModel(t, c.ID, body[0], body[1]); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d, want 422: %s", name, rec.Code, rec.Body)
		}
	}
	if rig.api.runner.activeSession(c.ID) == nil || rig.storedRow(c.ID).Model != "claude-test" {
		t.Fatal("a refused change stopped or changed the session")
	}

	// A repeat of the choice it has: 200, no restart, no audit row.
	if rec := rig.changeModel(t, c.ID, rig.provider, "claude-test"); rec.Code != http.StatusOK {
		t.Fatalf("repeat = %d: %s", rec.Code, rec.Body)
	}
	if rig.api.runner.activeSession(c.ID) == nil || len(rig.modelAuditSubjects()) != 0 {
		t.Fatal("a repeat restarted the session or wrote an audit row")
	}

	// The rights are Stop's: AgentMessages: Create.
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgRead))
	if rec := rig.changeModel(t, c.ID, "", "claude-other"); rec.Code != http.StatusForbidden {
		t.Fatalf("without AgentMessages: Create = %d, want 403", rec.Code)
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead))
	if rig.api.runner.activeSession(c.ID) == nil || rig.storedRow(c.ID).Model != "claude-test" {
		t.Fatal("a forbidden change touched the session")
	}

	// Single-reply: 409, left running.
	rig.db.mu.Lock()
	row := rig.db.convs[mustUUID(t, c.ID)]
	row.SingleReply = true
	rig.db.convs[row.ID] = row
	rig.db.mu.Unlock()
	if rec := rig.changeModel(t, c.ID, "", "claude-other"); rec.Code != http.StatusConflict {
		t.Fatalf("single-reply = %d, want 409", rec.Code)
	}
	if got := rig.storedRow(c.ID); rig.api.runner.activeSession(c.ID) == nil || got.Status == SessionStopped || got.Model != "claude-test" {
		t.Fatalf("a refused single-reply change stopped or changed the session (%q on %q)", got.Status, got.Model)
	}
	rig.db.mu.Lock()
	row.SingleReply = false
	rig.db.convs[row.ID] = row
	rig.db.mu.Unlock()

	// Failed (no harness left): 409, unchanged.
	f := rig.create(t, "second")
	rig.waitTurns(t, f.ID, 1)
	rig.endIdle(t, f.ID, 0)
	rig.db.mu.Lock()
	fr := rig.db.convs[mustUUID(t, f.ID)]
	fr.Status = "failed"
	rig.db.convs[fr.ID] = fr
	rig.db.mu.Unlock()
	if rec := rig.changeModel(t, f.ID, rig.second, "claude-test"); rec.Code != http.StatusConflict {
		t.Fatalf("failed session = %d, want 409: %s", rec.Code, rec.Body)
	}
	if got := rig.storedRow(f.ID); got.Model != "claude-test" || uuidString(got.ProviderID) != rig.provider {
		t.Fatalf("a refused change moved the choice to %s %s", uuidString(got.ProviderID), got.Model)
	}
}

// TestChangeModelFenceRefusesAMovedRow: the write is fenced on the choice
// and generation that were read, so a redirect or a launch in between wins.
func TestChangeModelFenceRefusesAMovedRow(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	cur := rig.storedRow(c.ID)
	p := sqlc.ChangeSessionModelParams{ProviderID: cur.ProviderID, ProviderName: "Claude", Model: "claude-other", ID: cur.ID,
		Generation: cur.Generation, OldProviderID: cur.ProviderID, OldModel: cur.Model, ChangedBy: "x", OldLabel: "x"}
	stale := p
	stale.Generation++
	if _, err := rig.db.ChangeSessionModel(context.Background(), stale); err != pgx.ErrNoRows {
		t.Errorf("stale generation = %v, want no rows", err)
	}
	moved := p
	moved.OldModel = "claude-other"
	if _, err := rig.db.ChangeSessionModel(context.Background(), moved); err != pgx.ErrNoRows {
		t.Errorf("moved choice = %v, want no rows", err)
	}
	if got := rig.storedRow(c.ID).Model; got != "claude-test" {
		t.Fatalf("a fenced write changed the model to %q", got)
	}
}

// TestChangeModelWaitsForAResumeInProgress: the stored path holds the
// session's resume mark, so a change cannot interleave with a resume that is
// launching: while one holds the mark the change waits and writes nothing,
// and once it lets go the change goes through.
func TestChangeModelWaitsForAResumeInProgress(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	done, ok := rig.api.runner.beginResume(c.ID)
	if !ok {
		t.Fatal("could not take the resume mark")
	}
	ch := make(chan *httptest.ResponseRecorder, 1)
	go func() { ch <- rig.changeModel(t, c.ID, "", "claude-other") }()
	select {
	case rec := <-ch:
		t.Fatalf("the change answered %d while a resume held the mark", rec.Code)
	case <-time.After(150 * time.Millisecond):
	}
	if got := rig.storedRow(c.ID).Model; got != "claude-test" {
		t.Fatalf("a change during a resume wrote %q", got)
	}
	done()
	select {
	case rec := <-ch:
		if rec.Code != http.StatusOK {
			t.Fatalf("change after the resume = %d: %s", rec.Code, rec.Body)
		}
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the change did not answer after the resume let go")
	}
}

// TestChangeModelRefusesWhileAHarnessIsStillUp: an idle session whose harness
// is still listed (on another server, or shutting down) is not changed: 409,
// nothing written; once it is gone the change goes through.
func TestChangeModelRefusesWhileAHarnessIsStillUp(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	rig.launcher.mu.Lock()
	rig.launcher.sessionLive = map[string][]string{c.ID: {"harness-elsewhere"}}
	rig.launcher.mu.Unlock()
	if rec := rig.changeModel(t, c.ID, "", "claude-other"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "try again") {
		t.Fatalf("change with a live harness = %d: %s", rec.Code, rec.Body)
	}
	if got := rig.storedRow(c.ID).Model; got != "claude-test" {
		t.Fatalf("a refused change wrote %q", got)
	}
	rig.launcher.mu.Lock()
	rig.launcher.sessionLive = nil
	rig.launcher.mu.Unlock()
	if rec := rig.changeModel(t, c.ID, "", "claude-other"); rec.Code != http.StatusOK {
		t.Fatalf("change after it went = %d: %s", rec.Code, rec.Body)
	}
}
