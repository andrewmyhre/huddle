package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// These tests cover Stop on a session with no run here (IMM-2466),
// through the real router and guard, over memConvDB. The SQL fence (the
// status and generation terms) is tested against Postgres in
// db/conversations_test.go, in CI.

// StopDormantSession mirrors the query: stopped, at the next
// generation, only while the row has the generation read and is idle or
// interrupted, and its queued messages unqueued in the same step.
func (m *memConvDB) StopDormantSession(_ context.Context, a sqlc.StopDormantSessionParams) (sqlc.StopDormantSessionRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.convs[a.ID]
	if !ok || c.Generation != a.Generation || (c.Status != SessionIdle && c.Status != SessionInterrupted) {
		return sqlc.StopDormantSessionRow{}, pgx.ErrNoRows
	}
	c.Status, c.Summary, c.Generation, c.UpdatedAt = SessionStopped, a.Summary, c.Generation+1, m.tickLocked()
	m.convs[a.ID] = c
	for i := range m.messages[a.ID] {
		m.messages[a.ID][i].Queued = false
	}
	return sqlc.StopDormantSessionRow(c), nil
}

// stopConv sends POST .../stop and answers within 5s or fails.
func (rig *convAPIRig) stopConv(t *testing.T, id string) *httptest.ResponseRecorder {
	t.Helper()
	ch := make(chan *httptest.ResponseRecorder, 1)
	go func() { ch <- rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, id), "") }()
	select {
	case rec := <-ch:
		return rec
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatalf("stop of %s did not answer within 5s", id)
		return nil
	}
}

// storedRow is session id's stored row.
func (rig *convAPIRig) storedRow(id string) sqlc.Session {
	var cid pgtype.UUID
	_ = cid.Scan(id)
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	return rig.db.convs[cid]
}

// wantStopped checks a 200 stop answer and the stored row: stopped, end
// reason stopped, at generation gen.
func wantStopped(t *testing.T, rig *convAPIRig, rec *httptest.ResponseRecorder, id string, gen int64) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("stop = %d, want 200: %s", rec.Code, rec.Body)
	}
	var out ConversationOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	if c := out.Body.Conversation; c.Status != SessionStopped || c.Summary == nil || c.Summary.EndReason != LabEndStopped {
		t.Errorf("answered %+v summary %+v, want stopped by the user", c, c.Summary)
	}
	if row := rig.storedRow(id); row.Status != SessionStopped || row.Generation != gen {
		t.Errorf("stored %s at generation %d, want stopped at %d", row.Status, row.Generation, gen)
	}
}

// TestSessionStopEndedIdle is the reported case: a session whose
// harness ended between turns (as an API restart leaves it: stored
// idle, no run anywhere) is stopped with 200, its earlier summary kept
// beside the new end reason. A message then does not resume it, and a
// second stop is 409 ended.
func TestSessionStopEndedIdle(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	before := rig.storedRow(c.ID)
	rec := rig.stopConv(t, c.ID)
	wantStopped(t, rig, rec, c.ID, before.Generation+1)
	var out ConversationOutput
	_ = json.Unmarshal(rec.Body.Bytes(), &out.Body)
	if s := out.Body.Conversation.Summary; s == nil || s.Messages != 1 {
		t.Errorf("summary %+v, want the earlier run's count kept (1 message)", s)
	}
	if got := rig.get(t, c.ID).Body.Conversation.Status; got != SessionStopped {
		t.Errorf("listed %s after the stop, want stopped", got)
	}
	if rec := rig.send(t, c.ID, "late"); rec.Code != http.StatusConflict {
		t.Errorf("send after the stop = %d, want 409: %s", rec.Code, rec.Body)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Errorf("%d harnesses launched, want 1 (no resume)", n)
	}
	if rec := rig.stopConv(t, c.ID); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errSessionEnded.Error()) {
		t.Errorf("second stop = %d %s, want 409 ended", rec.Code, rec.Body)
	}
}

// TestSessionStopDormantStatuses: with no run here and no harness up,
// idle and interrupted are stopped, their queued messages unqueued; queued
// and running are in flight on another server (409, try again), stopped
// and failed have ended (409 ended). A refused stop changes nothing.
func TestSessionStopDormantStatuses(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	for _, status := range []string{SessionIdle, SessionInterrupted} {
		id := rig.seedStatus(t, status)
		var cid pgtype.UUID
		_ = cid.Scan(id)
		// A queued message holding an attachment: the stop unqueues it and
		// the attachment, no longer waited for, is spent.
		rig.addAttachment(t, id)
		rig.db.mu.Lock()
		var aid string
		for k, im := range rig.db.images {
			if im.SessionID == cid {
				aid = uuidString(k)
			}
		}
		rig.db.messages[cid] = append(rig.db.messages[cid], sqlc.SessionMessage{
			SessionID: cid, N: 2, PromptID: "p2", Prompt: "waiting", Queued: true,
			Attachments: []byte(`[{"id":"` + aid + `"}]`),
		})
		rig.db.mu.Unlock()
		wantStopped(t, rig, rig.stopConv(t, id), id, 1)
		rig.db.mu.Lock()
		queued := rig.db.messages[cid][1].Queued
		rig.db.mu.Unlock()
		if queued {
			t.Errorf("%s: its queued message is still queued after the stop", status)
		}
		if left := rig.leftOf(id); !strings.HasSuffix(left, "attachments=0") {
			t.Errorf("%s: after the stop %s, want its spent attachment gone", status, left)
		}
	}
	for status, want := range map[string]error{
		SessionRunning: errRunningElsewhere, SessionQueued: errRunningElsewhere,
		SessionStopped: errSessionEnded, SessionFailed: errSessionEnded,
	} {
		id := rig.seedStatus(t, status)
		rec := rig.stopConv(t, id)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), want.Error()) {
			t.Errorf("stop of %s with no run here = %d %s, want 409 %q", status, rec.Code, rec.Body, want)
		}
		if row := rig.storedRow(id); row.Status != status || row.Generation != 0 {
			t.Errorf("%s after the refused stop: %s at %d, want it unchanged", status, row.Status, row.Generation)
		}
	}
}

// TestSessionStopHarnessLiveElsewhere: an idle session whose
// harness is still up (idle on another server) is not stopped under it:
// 409 naming the harness; 503 when the harnesses cannot be listed; 200
// once the harness is gone.
func TestSessionStopHarnessLiveElsewhere(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	id := rig.seedStatus(t, SessionIdle)
	rig.launcher.mu.Lock()
	rig.launcher.sessionLive = map[string][]string{id: {"harness-elsewhere"}}
	rig.launcher.mu.Unlock()
	if rec := rig.stopConv(t, id); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errDeleteHarnessLive.Error()) {
		t.Errorf("stop with a harness up elsewhere = %d %s, want 409 naming the harness", rec.Code, rec.Body)
	}
	rig.launcher.mu.Lock()
	rig.launcher.sessionLive = nil
	rig.launcher.liveErr = errors.New("driver down")
	rig.launcher.mu.Unlock()
	if rec := rig.stopConv(t, id); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("stop when the harnesses cannot be listed = %d, want 503: %s", rec.Code, rec.Body)
	}
	if row := rig.storedRow(id); row.Status != SessionIdle {
		t.Errorf("after the refused stops: %s, want idle", row.Status)
	}
	rig.launcher.mu.Lock()
	rig.launcher.liveErr = nil
	rig.launcher.mu.Unlock()
	wantStopped(t, rig, rig.stopConv(t, id), id, 1)
}

// TestSessionStopRacesAClaim: what changes the row between the stop's
// checks and its write wins, and the write is refused. A resume on another
// server claims it (running, the next generation): 409 in flight there. A
// run there that took a message at the same generation (running): the
// same. A claim whose run has since gone idle again (idle, the next
// generation): 409 busy, try again. Each leaves the row as the race left
// it.
func TestSessionStopRacesAClaim(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	for name, c := range map[string]struct {
		race       func(cid pgtype.UUID)
		want       error
		status     string
		generation int64
	}{
		"claimed": {func(cid pgtype.UUID) {
			if _, err := rig.db.ResumeSession(context.Background(), cid); err != nil {
				t.Error(err)
			}
		}, errRunningElsewhere, SessionRunning, 1},
		"woke at the same generation": {func(cid pgtype.UUID) {
			if _, err := rig.db.SetSessionStatus(context.Background(), sqlc.SetSessionStatusParams{ID: cid, Generation: 0, Status: SessionRunning}); err != nil {
				t.Error(err)
			}
		}, errRunningElsewhere, SessionRunning, 0},
		"claimed and idle again": {func(cid pgtype.UUID) {
			claimed, err := rig.db.ResumeSession(context.Background(), cid)
			if err != nil {
				t.Error(err)
			}
			if _, err := rig.db.SetSessionStatus(context.Background(), sqlc.SetSessionStatusParams{ID: cid, Generation: claimed.Generation, Status: SessionIdle}); err != nil {
				t.Error(err)
			}
		}, errSessionBusy, SessionIdle, 1},
	} {
		id := rig.seedStatus(t, SessionIdle)
		rig.api.beforeDormantStop = func(got string) {
			var cid pgtype.UUID
			_ = cid.Scan(got)
			c.race(cid)
		}
		rec := rig.stopConv(t, id)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), c.want.Error()) {
			t.Errorf("%s: stop = %d %s, want 409 %q", name, rec.Code, rec.Body, c.want)
		}
		if row := rig.storedRow(id); row.Status != c.status || row.Generation != c.generation {
			t.Errorf("%s: stored %s at %d, want %s at %d", name, row.Status, row.Generation, c.status, c.generation)
		}
	}
}

// TestSessionStopWaitsForAResume: a stop of a session being
// resumed here waits for the resume (its mark) rather than answering from
// the row as it was.
func TestSessionStopWaitsForAResume(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	id := rig.seedStatus(t, SessionIdle)
	done, ok := rig.api.runner.beginResume(id)
	if !ok {
		t.Fatal("could not take the resume mark")
	}
	ch := make(chan *httptest.ResponseRecorder, 1)
	go func() { ch <- rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, id), "") }()
	select {
	case rec := <-ch:
		done()
		t.Fatalf("stop answered %d while a resume was in progress, want it to wait: %s", rec.Code, rec.Body)
	case <-time.After(200 * time.Millisecond):
	}
	done()
	select {
	case rec := <-ch:
		wantStopped(t, rig, rec, id, 1)
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("stop did not answer after the resume ended")
	}
}

// TestSessionStopResumedMeanwhile: a stop that waited for a real
// resume here stops the run that resume launched (its harness is stopped),
// rather than reading the claimed row as in flight elsewhere.
func TestSessionStopResumedMeanwhile(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)

	// The resume holds its mark in its first harness listing, before its
	// claim.
	gate := make(chan struct{})
	rig.launcher.mu.Lock()
	rig.launcher.liveGate = gate
	rig.launcher.mu.Unlock()
	sent := make(chan *httptest.ResponseRecorder, 1)
	go func() { sent <- rig.send(t, c.ID, "again") }()
	waitUntil(t, "the resume holds its mark", func() bool { return rig.api.runner.resumingC(c.ID) != nil })
	stopped := make(chan *httptest.ResponseRecorder, 1)
	go func() { stopped <- rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, c.ID), "") }()
	time.Sleep(50 * time.Millisecond)
	rig.launcher.mu.Lock()
	rig.launcher.liveGate = nil
	rig.launcher.mu.Unlock()
	close(gate)
	select {
	case rec := <-sent:
		if rec.Code != http.StatusAccepted {
			t.Fatalf("the resuming message = %d, want 202: %s", rec.Code, rec.Body)
		}
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the resuming message did not answer")
	}
	select {
	case rec := <-stopped:
		if rec.Code != http.StatusOK {
			t.Fatalf("stop = %d, want 200: %s", rec.Code, rec.Body)
		}
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("stop did not answer")
	}
	if n := len(rig.launcher.all()); n != 2 {
		t.Fatalf("%d harnesses launched, want 2 (the first and the resume)", n)
	}
	if n := rig.launcher.all()[1].stopCount(); n != 1 {
		t.Errorf("the resumed harness was stopped %d times, want 1", n)
	}
	if got := rig.get(t, c.ID).Body.Conversation.Status; got != SessionStopped {
		t.Errorf("status after the stop = %s, want stopped", got)
	}
}
