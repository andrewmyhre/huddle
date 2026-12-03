package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// These tests cover POST .../conversations/{id}/resume (IMM-2552), which
// reopens a session a person stopped, through the real router and
// guard over memConvDB. The SQL fence is tested against Postgres in
// db/conversation_generation_test.go, in CI.

// resumeConv sends POST .../resume.
func (rig *convAPIRig) resumeConv(t *testing.T, id string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.do(t, http.MethodPost, convPath(ConversationResumePath, rig.project, id), "")
}

// wantReopened checks a 200 resume answer and the stored row: idle, end
// reason cleared, at generation gen.
func wantReopened(t *testing.T, rig *convAPIRig, rec *httptest.ResponseRecorder, id string, gen int64) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("resume = %d, want 200: %s", rec.Code, rec.Body)
	}
	var out ConversationOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	if c := out.Body.Conversation; c.Status != SessionIdle || (c.Summary != nil && c.Summary.EndReason != "") {
		t.Errorf("answered %+v summary %+v, want idle with no end reason", c, c.Summary)
	}
	if row := rig.storedRow(id); row.Status != SessionIdle || row.Generation != gen {
		t.Errorf("stored %s at generation %d, want idle at %d", row.Status, row.Generation, gen)
	}
}

// TestSessionResumeReopensStopped: a stopped session is reopened
// without launching anything, keeps its earlier summary, and the next
// message relaunches its harness on the same session.
func TestSessionResumeReopensStopped(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	stopGen := rig.storedRow(c.ID).Generation + 1
	wantStopped(t, rig, rig.stopConv(t, c.ID), c.ID, stopGen)
	gen := stopGen
	launched := len(rig.launcher.all())

	rec := rig.resumeConv(t, c.ID)
	wantReopened(t, rig, rec, c.ID, gen+1)
	var out ConversationOutput
	_ = json.Unmarshal(rec.Body.Bytes(), &out.Body)
	if s := out.Body.Conversation.Summary; s == nil || s.Messages != 1 {
		t.Errorf("summary %+v, want the earlier run's count kept (1 message)", s)
	}
	if n := len(rig.launcher.all()); n != launched {
		t.Errorf("%d harnesses after the resume, want %d (it launches nothing)", n, launched)
	}
	// The next message goes through the ordinary resume.
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("send after the resume = %d, want 202: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	if n := len(rig.launcher.all()); n != launched+1 {
		t.Errorf("%d harnesses after the message, want %d (one relaunch)", n, launched+1)
	}
}

// TestSessionResumeAlreadyOpen: a session that is not stopped is
// answered as it is, with no write; failed and single-reply ones are 409.
func TestSessionResumeAlreadyOpen(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	for _, status := range []string{SessionIdle, SessionInterrupted, SessionRunning, SessionQueued} {
		id := rig.seedStatus(t, status)
		rec := rig.resumeConv(t, id)
		if rec.Code != http.StatusOK {
			t.Errorf("resume of %s = %d, want 200: %s", status, rec.Code, rec.Body)
		}
		if row := rig.storedRow(id); row.Status != status || row.Generation != 0 {
			t.Errorf("%s after the resume: %s at %d, want it unchanged", status, row.Status, row.Generation)
		}
	}
	id := rig.seedStatus(t, SessionFailed)
	if rec := rig.resumeConv(t, id); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errSessionEnded.Error()) {
		t.Errorf("resume of failed = %d %s, want 409 ended", rec.Code, rec.Body)
	}
	id = rig.seedStatus(t, SessionStopped)
	var cid pgtype.UUID
	_ = cid.Scan(id)
	rig.db.mu.Lock()
	c := rig.db.convs[cid]
	c.SingleReply = true
	rig.db.convs[cid] = c
	rig.db.mu.Unlock()
	if rec := rig.resumeConv(t, id); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errSingleReply.Error()) {
		t.Errorf("resume of a stopped single-reply = %d %s, want 409 single-reply", rec.Code, rec.Body)
	}
	if row := rig.storedRow(id); row.Status != SessionStopped {
		t.Errorf("single-reply after the refusal: %s, want stopped", row.Status)
	}
}

// TestSessionResumeTwice: a double click. Sequential and concurrent
// repeats all answer 200 idle, and the row is claimed once (one generation).
func TestSessionResumeTwice(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	id := rig.seedStatus(t, SessionStopped)
	wantReopened(t, rig, rig.resumeConv(t, id), id, 1)
	wantReopened(t, rig, rig.resumeConv(t, id), id, 1)

	id = rig.seedStatus(t, SessionStopped)
	var wg sync.WaitGroup
	recs := make([]*httptest.ResponseRecorder, 8)
	for i := range recs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recs[i] = rig.resumeConv(t, id)
		}()
	}
	wg.Wait()
	for _, rec := range recs {
		wantReopened(t, rig, rec, id, 1)
	}
	if n := len(rig.launcher.all()); n != 0 {
		t.Errorf("%d harnesses launched, want 0", n)
	}
}

// TestSessionResumeNotYours: another project's session is 404
// through this project's path, and nothing changes.
func TestSessionResumeNotYours(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	id := rig.seedStatus(t, SessionStopped)
	// Without the permission in the other project the guard refuses first.
	if rec := rig.do(t, http.MethodPost, convPath(ConversationResumePath, rig.other, id), ""); rec.Code != http.StatusForbidden {
		t.Errorf("resume through a project the caller holds nothing in = %d, want 403: %s", rec.Code, rec.Body)
	}
	// With it, the session still is not that project's: 404.
	grants := grantsIn(rig.project, msgCreate)
	for k, v := range grantsIn(rig.other, msgCreate) {
		grants[k] = v
	}
	rig.authz.set(grants)
	if rec := rig.do(t, http.MethodPost, convPath(ConversationResumePath, rig.other, id), ""); rec.Code != http.StatusNotFound {
		t.Errorf("resume through the other project = %d, want 404: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodPost, convPath(ConversationResumePath, rig.project, "00000000-0000-4000-8000-000000000000"), ""); rec.Code != http.StatusNotFound {
		t.Errorf("resume of an unknown id = %d, want 404: %s", rec.Code, rec.Body)
	}
	if row := rig.storedRow(id); row.Status != SessionStopped || row.Generation != 0 {
		t.Errorf("after the refused resumes: %s at %d, want stopped at 0", row.Status, row.Generation)
	}
}
