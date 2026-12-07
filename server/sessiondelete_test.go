package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests cover deleting sessions (IMM-2449) through the real
// router and guard, over memConvDB. The SQL (the status fence and the
// cascade to every child table) is tested against Postgres in
// db/conversations_test.go, in CI.

// DeleteSession mirrors the query: a row of the project that no run
// owns is deleted, and its messages, events and attachments with it, as
// the ON DELETE CASCADE of each child table does.
func (m *memConvDB) DeleteSession(ctx context.Context, a sqlc.DeleteSessionParams) (int64, error) {
	// As pgx: a context already ended runs nothing.
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.convs[a.ID]
	if !ok || c.ProjectID != a.ProjectID || sessionInFlightStatus(c.Status) {
		return 0, nil
	}
	// As the query: a running or queued session below it leaves it alone
	// (IMM-3101).
	if len(m.runningBelowLocked(a.ID)) > 0 {
		return 0, nil
	}
	// Its sub-sessions go with it, to any depth (ON DELETE CASCADE on
	// parent_conversation_id, IMM-2652).
	gone := map[pgtype.UUID]bool{a.ID: true}
	for grew := true; grew; {
		grew = false
		for id, ch := range m.convs {
			if !gone[id] && gone[ch.ParentSessionID] {
				gone[id], grew = true, true
			}
		}
	}
	for id := range gone {
		delete(m.convs, id)
		delete(m.messages, id)
		delete(m.events, id)
	}
	for id, im := range m.images {
		if gone[im.SessionID] {
			delete(m.images, id)
		}
	}
	return 1, nil
}

// CountSessionDescendants is the query's: the sessions below id,
// to any depth.
func (m *memConvDB) CountSessionDescendants(_ context.Context, id pgtype.UUID) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	below := map[pgtype.UUID]bool{}
	for grew := true; grew; {
		grew = false
		for cid, ch := range m.convs {
			if !below[cid] && ch.ParentSessionID.Valid && (ch.ParentSessionID == id || below[ch.ParentSessionID]) {
				below[cid], grew = true, true
			}
		}
	}
	return int64(len(below)), nil
}

// ListSessionDescendantIDs is the query's: the ids below id, to any depth.
func (m *memConvDB) ListSessionDescendantIDs(_ context.Context, id pgtype.UUID) ([]pgtype.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	below := map[pgtype.UUID]bool{}
	for grew := true; grew; {
		grew = false
		for cid, ch := range m.convs {
			if !below[cid] && ch.ParentSessionID.Valid && (ch.ParentSessionID == id || below[ch.ParentSessionID]) {
				below[cid], grew = true, true
			}
		}
	}
	out := make([]pgtype.UUID, 0, len(below))
	for cid := range below {
		out = append(out, cid)
	}
	return out, nil
}

// ListRunningSessionDescendantTitles is the query's: the titles below id, to
// any depth, that are running or queued.
func (m *memConvDB) ListRunningSessionDescendantTitles(_ context.Context, id pgtype.UUID) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runningBelowLocked(id), nil
}

// runningBelowLocked is the titles below id, to any depth, that are running
// or queued. m.mu must be held.
func (m *memConvDB) runningBelowLocked(id pgtype.UUID) []string {
	below := map[pgtype.UUID]bool{}
	for grew := true; grew; {
		grew = false
		for cid, ch := range m.convs {
			if !below[cid] && ch.ParentSessionID.Valid && (ch.ParentSessionID == id || below[ch.ParentSessionID]) {
				below[cid], grew = true, true
			}
		}
	}
	var out []string
	for cid := range below {
		if c := m.convs[cid]; c.Status == SessionRunning || c.Status == SessionQueued {
			out = append(out, c.Title)
		}
	}
	return out
}

// ListProjectSessionIDsByStatus mirrors the query: oldest first.
func (m *memConvDB) ListProjectSessionIDsByStatus(_ context.Context, a sqlc.ListProjectSessionIDsByStatusParams) ([]pgtype.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var rows []sqlc.Session
	for _, c := range m.convs {
		if c.ProjectID == a.ProjectID && slices.Contains(a.Statuses, c.Status) {
			rows = append(rows, c)
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].CreatedAt.Time.Equal(rows[j].CreatedAt.Time) {
			return rows[i].CreatedAt.Time.Before(rows[j].CreatedAt.Time)
		}
		return uuidString(rows[i].ID) < uuidString(rows[j].ID)
	})
	out := []pgtype.UUID{}
	for i, c := range rows {
		if int32(i) >= a.RowLimit {
			break
		}
		out = append(out, c.ID)
	}
	return out, nil
}

// CountProjectSessionsByStatus mirrors the query.
func (m *memConvDB) CountProjectSessionsByStatus(_ context.Context, a sqlc.CountProjectSessionsByStatusParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for _, c := range m.convs {
		if c.ProjectID == a.ProjectID && slices.Contains(a.Statuses, c.Status) {
			n++
		}
	}
	return n, nil
}

// leftOf is what memConvDB still holds for session id: its row, its
// messages, its events and its attachments, as "row=1 messages=2 ...".
func (rig *convAPIRig) leftOf(id string) string {
	var cid pgtype.UUID
	_ = cid.Scan(id)
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	_, row := rig.db.convs[cid]
	images := 0
	for _, im := range rig.db.images {
		if im.SessionID == cid {
			images++
		}
	}
	r := 0
	if row {
		r = 1
	}
	return fmt.Sprintf("row=%d messages=%d events=%d attachments=%d", r, len(rig.db.messages[cid]), len(rig.db.events[cid]), images)
}

// storedStatus is session id's stored status, which a bulk delete
// lists by; the live one GET answers can lead it by a flush.
func (rig *convAPIRig) storedStatus(id string) string {
	var cid pgtype.UUID
	_ = cid.Scan(id)
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	return rig.db.convs[cid].Status
}

const nothingLeft = "row=0 messages=0 events=0 attachments=0"

// grantDelete gives the test user the rig's usual permissions plus
// AgentConversations: Delete in the rig's project.
func (rig *convAPIRig) grantDelete() {
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, reqPatch, convDelete))
}

// deleteConv sends DELETE .../conversations/{id} and answers within 5s or
// fails: a delete that waits on a run that never stops must fail as an
// assertion here, not hang the package.
func (rig *convAPIRig) deleteConv(t *testing.T, project, id string) *httptest.ResponseRecorder {
	t.Helper()
	ch := make(chan *httptest.ResponseRecorder, 1)
	go func() { ch <- rig.do(t, http.MethodDelete, convPath(ConversationPath, project, id), "") }()
	select {
	case rec := <-ch:
		return rec
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatalf("delete of %s did not answer within 5s", id)
		return nil
	}
}

// addAttachment stores an attachment record for session id.
func (rig *convAPIRig) addAttachment(t *testing.T, id string) {
	t.Helper()
	var cid pgtype.UUID
	if err := cid.Scan(id); err != nil {
		t.Fatal(err)
	}
	aid, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.db.InsertSessionAttachment(context.Background(), sqlc.InsertSessionAttachmentParams{
		ID: aid, SessionID: cid, MediaType: "image/png", Data: []byte("png"),
	}); err != nil {
		t.Fatal(err)
	}
}

// seedStatus stores a session of the rig's project in status with no
// run here, holding one message and one event: one another server runs
// (running, queued) or one that ended there.
func (rig *convAPIRig) seedStatus(t *testing.T, status string) string {
	t.Helper()
	id, cid := rig.seededSession(t, 1)
	rig.setStatus(cid, status)
	rig.db.mu.Lock()
	c := rig.db.convs[cid]
	c.CreatedAt = rig.db.tickLocked()
	rig.db.convs[cid] = c
	rig.db.messages[cid] = []sqlc.SessionMessage{{SessionID: cid, N: 1, PromptID: "p1", Prompt: "hello"}}
	rig.db.mu.Unlock()
	return id
}

// TestSessionDeleteEndedAndRunning: an ended (idle, no run
// here) and a running session are each deleted with 204 (a queued one:
// TestSessionDeleteQueuedReleasesItsSlot),
// with nothing left of them (row, messages, events, attachments), and the
// running one's harness was stopped. A session not deleted keeps all
// of its rows.
func TestSessionDeleteEndedAndRunning(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.grantDelete()
	keep := rig.seedStatus(t, SessionStopped)
	rig.addAttachment(t, keep)

	// Ended: its first turn is completed by hand, then it ends idle.
	ended := rig.create(t, "ended")
	waitUntil(t, "launch", func() bool { return len(rig.launcher.all()) == 1 })
	sess := rig.launcher.all()[0]
	waitUntil(t, "prompt sent", func() bool { return len(sess.promptList()) == 1 })
	sess.send(
		agentEvent("main", rig.plan.next(), &harnessv1.Message{Text: "answer 1"}),
		agentEvent("main", rig.plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: "conv-" + ended.ID + "-1", Success: true}),
	)
	rig.waitTurns(t, ended.ID, 1)
	rig.endIdle(t, ended.ID, 0)
	rig.addAttachment(t, ended.ID)
	// A count of launches without Hello, as a failed resume leaves one: the
	// delete forgets it with the session.
	rig.api.runner.noteNoHello(ended.ID)

	// Running: its first turn hangs.
	running := rig.create(t, "running")
	waitUntil(t, "second launch", func() bool { return len(rig.launcher.all()) == 2 })
	runSess := rig.launcher.all()[1]
	waitUntil(t, "running prompt sent", func() bool { return len(runSess.promptList()) == 1 })
	rig.addAttachment(t, running.ID)
	waitUntil(t, "the running session's message and events stored", func() bool {
		left := rig.leftOf(running.ID)
		return strings.HasPrefix(left, "row=1 messages=1") && !strings.Contains(left, "events=0")
	})

	for name, id := range map[string]string{"ended": ended.ID, "running": running.ID} {
		if left := rig.leftOf(id); !strings.HasPrefix(left, "row=1 messages=1") || strings.Contains(left, "events=0") || strings.HasSuffix(left, "attachments=0") {
			t.Fatalf("%s before the delete: %s, want its row, message, events and attachment (the control)", name, left)
		}
		if rec := rig.deleteConv(t, rig.project, id); rec.Code != http.StatusNoContent {
			t.Fatalf("delete %s = %d, want 204: %s", name, rec.Code, rec.Body)
		}
		if left := rig.leftOf(id); left != nothingLeft {
			t.Errorf("%s after the delete: %s, want %s", name, left, nothingLeft)
		}
		if rec := rig.do(t, http.MethodGet, convPath(ConversationPath, rig.project, id), ""); rec.Code != http.StatusNotFound {
			t.Errorf("get %s after the delete = %d, want 404", name, rec.Code)
		}
		if rig.api.runner.activeSession(id) != nil {
			t.Errorf("%s is still in flight after the delete", name)
		}
	}
	rig.api.runner.mu.Lock()
	_, counted := rig.api.runner.noHello[ended.ID]
	rig.api.runner.mu.Unlock()
	if counted {
		t.Error("the deleted session's no-Hello count was kept")
	}
	if n := runSess.stopCount(); n != 1 {
		t.Errorf("the running session's harness was stopped %d times, want 1", n)
	}
	if left := rig.leftOf(keep); left != "row=1 messages=1 events=1 attachments=1" {
		t.Errorf("the session not deleted holds %s, want all of it", left)
	}
	if rec := rig.deleteConv(t, rig.project, ended.ID); rec.Code != http.StatusNotFound {
		t.Errorf("second delete = %d, want 404", rec.Code)
	}
}

// slotKeyOf is the slot line key of the rig's provider.
func (rig *convAPIRig) slotKeyOf(t *testing.T) string {
	t.Helper()
	var p pgtype.UUID
	if err := p.Scan(rig.provider); err != nil {
		t.Fatal(err)
	}
	return slotKey(p)
}

// limitedRig is a rig whose provider runs one turn at a time, every first
// turn hanging until the test completes it, with a holding session
// whose turn has the slot and two more queued behind it, in that order. The
// two queued ones each ran a first turn already and wait with their harness
// up for a follow-up's turn: a session that has not launched yet holds
// no harness (IMM-2438), and the delete tests need one with a harness to
// stop (TestSessionDeleteQueuedWithNoHarness covers the other).
func limitedRig(t *testing.T) (rig *convAPIRig, holder, first, second Conversation) {
	t.Helper()
	rig = newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true, 2: true}})
	rig.grantDelete()
	// The provider has no limit while the three launch, so each has a
	// harness and a first turn running.
	// One at a time, so the harnesses launch in this order.
	for i, text := range []string{"holder", "first queued", "second queued"} {
		c := rig.create(t, text)
		switch i {
		case 0:
			holder = c
		case 1:
			first = c
		default:
			second = c
		}
		waitUntil(t, "its harness and prompt", func() bool {
			all := rig.launcher.all()
			return len(all) == i+1 && len(all[i].promptList()) == 1
		})
	}
	// A later turn reads the provider's limit as it is now.
	one := int32(1)
	rig.limit.Store(&one)
	rig.api.runner.slots.limitOf = func(context.Context, pgtype.UUID) (*int32, error) { return rig.limit.Load(), nil }
	for i, c := range []Conversation{first, second} {
		rig.launcher.all()[i+1].send(
			agentEvent("main", rig.plan.next(), &harnessv1.Message{Text: "answer 1"}),
			agentEvent("main", rig.plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: "conv-" + c.ID + "-1", Success: true}),
		)
		rig.waitTurns(t, c.ID, 1)
	}
	waitUntil(t, "only the holder holds a slot", func() bool {
		running, _ := rig.api.runner.slots.counts(rig.slotKeyOf(t))
		return running == 1
	})
	for _, c := range []Conversation{first, second} {
		if rec := rig.send(t, c.ID, "queued follow-up"); rec.Code != http.StatusAccepted {
			t.Fatalf("send = %d: %s", rec.Code, rec.Body)
		}
		waitUntil(t, "stored queued", func() bool { return rig.storedStatus(c.ID) == SessionQueued })
	}
	if running, waiting := rig.api.runner.slots.counts(rig.slotKeyOf(t)); running != 1 || waiting != 2 {
		t.Fatalf("slots = %d running, %d waiting; want 1 and 2 (the control)", running, waiting)
	}
	return rig, holder, first, second
}

// TestSessionDeleteQueuedReleasesItsSlot: deleting a session
// waiting for its provider's slot takes it out of the line, so the one
// behind it is next, and gets the slot when the holder's turn completes.
func TestSessionDeleteQueuedReleasesItsSlot(t *testing.T) {
	t.Parallel()
	rig, holder, first, second := limitedRig(t)
	if rec := rig.deleteConv(t, rig.project, first.ID); rec.Code != http.StatusNoContent {
		t.Fatalf("delete queued = %d, want 204: %s", rec.Code, rec.Body)
	}
	if left := rig.leftOf(first.ID); left != nothingLeft {
		t.Errorf("after the delete: %s", left)
	}
	if running, waiting := rig.api.runner.slots.counts(rig.slotKeyOf(t)); running != 1 || waiting != 1 {
		t.Errorf("slots after the delete = %d running, %d waiting; want 1 and 1", running, waiting)
	}
	// The holder's turn completes; the slot goes to the second, whose
	// prompt is then sent.
	sess := rig.launcher.all()[0]
	sess.send(
		agentEvent("main", rig.plan.next(), &harnessv1.Message{Text: "answer 1"}),
		agentEvent("main", rig.plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: "conv-" + holder.ID + "-1", Success: true}),
	)
	waitUntil(t, "the second queued session runs", func() bool {
		return rig.get(t, second.ID).Body.Conversation.Status == SessionRunning
	})
	if n := len(rig.launcher.all()[2].promptList()); n != 2 {
		t.Errorf("the second queued session was sent %d prompts, want 2 (its first turn and the follow-up)", n)
	}
}

// TestSessionDeleteInFlightElsewhereIs409: a session stored
// running or queued with no run here is in flight on another server: the
// delete answers 409, as Stop and a message do, and nothing of it is
// deleted.
func TestSessionDeleteInFlightElsewhereIs409(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.grantDelete()
	for _, status := range []string{SessionRunning, SessionQueued} {
		id := rig.seedStatus(t, status)
		rec := rig.deleteConv(t, rig.project, id)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errRunningElsewhere.Error()) {
			t.Errorf("delete of one %s elsewhere = %d %s, want 409 in flight on another server", status, rec.Code, rec.Body)
		}
		if left := rig.leftOf(id); left != "row=1 messages=1 events=1 attachments=0" {
			t.Errorf("%s elsewhere after the refused delete: %s, want all of it", status, left)
		}
	}
}

// TestSessionDeleteRacesAMessage: a message sent to an ended
// session while it is being deleted does not resume it: it waits for
// the delete and answers 404, no harness is launched for it and nothing is
// stored. beforeDelete runs with the session stopped and its resume
// mark held, and returns once the message is waiting (or, without the
// mark, has been answered).
func TestSessionDeleteRacesAMessage(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.grantDelete()
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)

	waiting := make(chan struct{}, 1)
	rig.api.resumeWait = func() { waiting <- struct{}{} }
	answer := make(chan *httptest.ResponseRecorder, 1)
	rig.api.beforeDelete = func(string) {
		go func() { answer <- rig.send(t, c.ID, "late") }()
		select {
		case <-waiting:
		case rec := <-answer:
			answer <- rec
		case <-time.After(5 * time.Second):
		}
	}
	if rec := rig.deleteConv(t, rig.project, c.ID); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204: %s", rec.Code, rec.Body)
	}
	select {
	case rec := <-answer:
		if rec.Code != http.StatusNotFound {
			t.Errorf("message during the delete = %d, want 404: %s", rec.Code, rec.Body)
		}
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the message was not answered")
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Errorf("%d harnesses launched, want 1 (none for the message)", n)
	}
	if left := rig.leftOf(c.ID); left != nothingLeft {
		t.Errorf("after the delete: %s", left)
	}
}

// TestSessionDeleteEndsTheStream: an open event stream of a deleted
// session ends with event: end and status deleted, and no error frame:
// for one in flight here (stopped by the delete, so it may end stopped) and
// for one whose row is gone under it (deleted by another server).
func TestSessionDeleteEndsTheStream(t *testing.T) {
	t.Parallel()
	t.Run("in flight here", func(t *testing.T) {
		rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
		rig.grantDelete()
		srv := streamServer(t, rig)
		c := rig.create(t, "hello")
		waitUntil(t, "prompt sent", func() bool {
			return len(rig.launcher.all()) == 1 && len(rig.launcher.all()[0].promptList()) == 1
		})
		s := rig.openStream(t, srv, rig.project, c.ID, "", nil)
		if rec := rig.deleteConv(t, rig.project, c.ID); rec.Code != http.StatusNoContent {
			t.Fatalf("delete = %d: %s", rec.Code, rec.Body)
		}
		for {
			f := s.nextEvent(t, "the end event")
			if f.event == "" {
				continue
			}
			if f.event != "end" || (f.data != `{"status":"deleted"}` && f.data != `{"status":"stopped"}`) {
				t.Fatalf("frame = %+v, want end with status deleted or stopped", f)
			}
			break
		}
	})
	t.Run("row gone", func(t *testing.T) {
		rig := newConvAPIRig(t, nil)
		srv := streamServer(t, rig)
		rig.api.streamPoll = 10 * time.Millisecond
		id, cid := rig.seededSession(t, 1)
		s := rig.openStream(t, srv, rig.project, id, "", nil)
		s.nextEvent(t, "event 1")
		rig.db.mu.Lock()
		delete(rig.db.convs, cid)
		delete(rig.db.events, cid)
		rig.db.mu.Unlock()
		f := s.nextEvent(t, "the end event")
		if f.event != "end" || f.data != `{"status":"deleted"}` {
			t.Fatalf("frame = %+v, want end with status deleted", f)
		}
	})
}

// TestSessionDeleteRefusals: without AgentConversations: Delete both
// routes answer 403 and delete nothing; a session of another project,
// with the verb held in both, answers 404 and is kept; an unknown project's
// bulk delete is 404; a bulk delete without a status is 422.
func TestSessionDeleteRefusals(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)

	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, reqPatch))
	if rec := rig.deleteConv(t, rig.project, c.ID); rec.Code != http.StatusForbidden {
		t.Errorf("delete without the verb = %d, want 403", rec.Code)
	}
	if rec := rig.do(t, http.MethodDelete, convPath(ConversationsPath, rig.project, "")+"?status=idle", ""); rec.Code != http.StatusForbidden {
		t.Errorf("bulk delete without the verb = %d, want 403", rec.Code)
	}
	if left := rig.leftOf(c.ID); !strings.HasPrefix(left, "row=1") {
		t.Errorf("after the refusals: %s, want it kept", left)
	}

	all := grantsIn(rig.project, convRead, convDelete)
	for k := range grantsIn(rig.other, convRead, convDelete) {
		all[k] = true
	}
	rig.authz.set(all)
	if rec := rig.deleteConv(t, rig.other, c.ID); rec.Code != http.StatusNotFound {
		t.Errorf("delete through another project = %d, want 404", rec.Code)
	}
	if rec := rig.do(t, http.MethodDelete, convPath(ConversationsPath, rig.other, "")+"?status=idle&limit=100", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":0`) {
		t.Errorf("bulk delete in the other project = %d %s, want 200 deleting none", rec.Code, rec.Body)
	}
	if left := rig.leftOf(c.ID); !strings.HasPrefix(left, "row=1") {
		t.Errorf("after the other project's deletes: %s, want it kept", left)
	}
	for _, q := range []string{"", "?status=", "?status=deleted"} {
		if rec := rig.do(t, http.MethodDelete, convPath(ConversationsPath, rig.project, "")+q, ""); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("bulk delete with %q = %d, want 422: %s", q, rec.Code, rec.Body)
		}
	}
	unknown, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	all = grantsIn(uuidString(unknown), convDelete)
	rig.authz.set(all)
	if rec := rig.do(t, http.MethodDelete, convPath(ConversationsPath, uuidString(unknown), "")+"?status=idle", ""); rec.Code != http.StatusNotFound {
		t.Errorf("bulk delete in an unknown project = %d, want 404", rec.Code)
	}
}

// bulk sends DELETE .../conversations?status=... and decodes the answer.
// A call naming neither limit nor dry_run gets limit=100, the bound.
func (rig *convAPIRig) bulk(t *testing.T, statuses string) DeleteConversationsOutput {
	t.Helper()
	if !strings.Contains(statuses, "limit=") && !strings.Contains(statuses, "dry_run=") {
		statuses += "&limit=100"
	}
	ch := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		ch <- rig.do(t, http.MethodDelete, convPath(ConversationsPath, rig.project, "")+"?status="+statuses, "")
	}()
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-ch:
	case <-time.After(loadFactor * 10 * time.Second):
		t.Fatal("bulk delete did not answer within 10s")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("bulk delete = %d: %s", rec.Code, rec.Body)
	}
	var out DeleteConversationsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestSessionDeleteManyClearsTheQueue: status=queued deletes the
// sessions waiting for a slot here and nothing else, counts one
// queued on another server as skipped (kept), and the holder's turn then
// completes with nobody left waiting.
func TestSessionDeleteManyClearsTheQueue(t *testing.T) {
	t.Parallel()
	rig, holder, first, second := limitedRig(t)
	elsewhere := rig.seedStatus(t, SessionQueued)
	stopped := rig.seedStatus(t, SessionStopped)
	out := rig.bulk(t, "queued")
	if out.Body.Deleted != 2 || out.Body.Skipped != 1 || out.Body.HasMore {
		t.Errorf("bulk = %+v, want 2 deleted, 1 skipped, no more", out.Body)
	}
	for _, id := range []string{first.ID, second.ID} {
		if left := rig.leftOf(id); left != nothingLeft {
			t.Errorf("queued %s after the bulk delete: %s", id, left)
		}
	}
	for name, id := range map[string]string{"holder": holder.ID, "queued elsewhere": elsewhere, "stopped": stopped} {
		if left := rig.leftOf(id); !strings.HasPrefix(left, "row=1") {
			t.Errorf("%s after the bulk delete: %s, want it kept", name, left)
		}
	}
	if running, waiting := rig.api.runner.slots.counts(rig.slotKeyOf(t)); running != 1 || waiting != 0 {
		t.Errorf("slots after the bulk delete = %d running, %d waiting; want 1 and 0", running, waiting)
	}
}

// TestSessionDeleteManyIsBounded: one call deletes at most
// maxBulkDelete, oldest first, and says more remain; the next call deletes
// the rest. Several statuses are taken at once, and a status not named is
// left alone.
func TestSessionDeleteManyIsBounded(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.grantDelete()
	var ids []string
	for i := 0; i < maxBulkDelete+1; i++ {
		status := SessionIdle
		if i%2 == 1 {
			status = SessionFailed
		}
		ids = append(ids, rig.seedStatus(t, status))
	}
	kept := rig.seedStatus(t, SessionStopped)
	out := rig.bulk(t, "idle,failed")
	if out.Body.Deleted != maxBulkDelete || out.Body.Skipped != 0 || !out.Body.HasMore {
		t.Fatalf("first call = %+v, want %d deleted and has_more", out.Body, maxBulkDelete)
	}
	if left := rig.leftOf(ids[len(ids)-1]); !strings.HasPrefix(left, "row=1") {
		t.Errorf("the newest after the first call: %s, want it kept for the next (oldest first)", left)
	}
	if left := rig.leftOf(ids[0]); left != nothingLeft {
		t.Errorf("the oldest after the first call: %s", left)
	}
	out = rig.bulk(t, "idle,failed")
	if out.Body.Deleted != 1 || out.Body.HasMore {
		t.Errorf("second call = %+v, want 1 deleted and no more", out.Body)
	}
	if left := rig.leftOf(kept); !strings.HasPrefix(left, "row=1") {
		t.Errorf("the stopped one: %s, want it kept", left)
	}
}

// TestSessionDeleteWaitsForAResume: a delete that finds a resume of
// the session in progress here waits for it to end, rather than
// refusing or deleting under it, and then deletes.
func TestSessionDeleteWaitsForAResume(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.grantDelete()
	id := rig.seedStatus(t, SessionIdle)
	done, ok := rig.api.runner.beginResume(id)
	if !ok {
		t.Fatal("could not take the resume mark")
	}
	ch := make(chan *httptest.ResponseRecorder, 1)
	go func() { ch <- rig.do(t, http.MethodDelete, convPath(ConversationPath, rig.project, id), "") }()
	select {
	case rec := <-ch:
		done()
		t.Fatalf("delete answered %d while a resume was in progress, want it to wait: %s", rec.Code, rec.Body)
	case <-time.After(200 * time.Millisecond):
	}
	done()
	select {
	case rec := <-ch:
		if rec.Code != http.StatusNoContent {
			t.Errorf("delete after the resume ended = %d, want 204: %s", rec.Code, rec.Body)
		}
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("delete did not answer after the resume ended")
	}
	if left := rig.leftOf(id); left != nothingLeft {
		t.Errorf("after the delete: %s", left)
	}
}

// TestSessionDeleteManyStopsTogether: the bulk delete asks every run
// here among the matches to stop before it waits for any, so the call
// waits about one stop, not one per session. Each queued
// session's harness stop is held; both must have been asked to stop
// while the first is still held.
func TestSessionDeleteManyStopsTogether(t *testing.T) {
	t.Parallel()
	rig, _, _, _ := limitedRig(t)
	hold := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(hold) }) }
	t.Cleanup(release)
	queued := rig.launcher.all()[1:3]
	for _, s := range queued {
		s.mu.Lock()
		s.holdStop = hold
		s.mu.Unlock()
	}
	done := make(chan DeleteConversationsOutput, 1)
	go func() { done <- rig.bulk(t, "queued") }()
	waitUntil(t, "both queued harnesses asked to stop", func() bool {
		return queued[0].stopCount() == 1 && queued[1].stopCount() == 1
	})
	release()
	select {
	case out := <-done:
		if out.Body.Deleted != 2 {
			t.Errorf("bulk = %+v, want 2 deleted", out.Body)
		}
	case <-time.After(loadFactor * 10 * time.Second):
		t.Fatal("bulk delete did not answer")
	}
}

// TestSessionDeleteDeletedFirstElsewhere: a session another
// request deletes between the listing (or the read) and this delete is
// gone, not refused: a single delete answers 404 and a bulk delete neither
// counts it deleted nor skipped.
func TestSessionDeleteDeletedFirstElsewhere(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.grantDelete()
	gone := rig.seedStatus(t, SessionIdle)
	other := rig.seedStatus(t, SessionIdle)
	rig.api.beforeDelete = func(id string) {
		if id != gone {
			return
		}
		var cid pgtype.UUID
		_ = cid.Scan(id)
		rig.db.mu.Lock()
		delete(rig.db.convs, cid)
		rig.db.mu.Unlock()
	}
	out := rig.bulk(t, "idle")
	if out.Body.Deleted != 1 || out.Body.Skipped != 0 {
		t.Errorf("bulk = %+v, want 1 deleted and none skipped", out.Body)
	}
	if left := rig.leftOf(other); left != nothingLeft {
		t.Errorf("the other after the bulk delete: %s", left)
	}
	again := rig.seedStatus(t, SessionIdle)
	rig.api.beforeDelete = func(id string) {
		var cid pgtype.UUID
		_ = cid.Scan(id)
		rig.db.mu.Lock()
		delete(rig.db.convs, cid)
		rig.db.mu.Unlock()
	}
	if rec := rig.deleteConv(t, rig.project, again); rec.Code != http.StatusNotFound {
		t.Errorf("single delete of one deleted first = %d, want 404", rec.Code)
	}
}

// TestSessionDeleteStillStoppingIs503: a delete whose request ends
// before the run here has stopped answers 503 and deletes nothing; the
// session ends stopped, and a delete after that succeeds.
func TestSessionDeleteStillStoppingIs503(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.grantDelete()
	hold := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(hold) }) }
	t.Cleanup(release)
	rig.launcher.mu.Lock()
	rig.launcher.holdStop = hold
	rig.launcher.mu.Unlock()
	c := rig.create(t, "hello")
	waitUntil(t, "prompt sent", func() bool {
		return len(rig.launcher.all()) == 1 && len(rig.launcher.all()[0].promptList()) == 1
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodDelete, convPath(ConversationPath, rig.project, c.ID), nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rec := httptest.NewRecorder()
	answered := make(chan struct{})
	go func() { rig.h.ServeHTTP(rec, req); close(answered) }()
	select {
	case <-answered:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("delete did not answer once its request ended")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("delete while still stopping = %d, want 503: %s", rec.Code, rec.Body)
	}
	if left := rig.leftOf(c.ID); !strings.HasPrefix(left, "row=1") {
		t.Errorf("after the 503: %s, want it kept", left)
	}
	release()
	waitUntil(t, "stopped", func() bool { return rig.storedStatus(c.ID) == SessionStopped })
	if rec := rig.deleteConv(t, rig.project, c.ID); rec.Code != http.StatusNoContent {
		t.Errorf("delete once stopped = %d, want 204: %s", rec.Code, rec.Body)
	}
}

// TestSessionDeleteHarnessLiveElsewhereIs409: a session stored
// idle with no run here, whose harness the driver still lists (an idle
// session on another server keeps its harness up), is not deleted
// under it: 409, singly and in bulk (skipped, not stopped by this call). A
// listing error refuses with 503. Once the harness is gone it deletes.
func TestSessionDeleteHarnessLiveElsewhereIs409(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.grantDelete()
	id := rig.seedStatus(t, SessionIdle)
	rig.launcher.mu.Lock()
	rig.launcher.sessionLive = map[string][]string{id: {"harness-elsewhere"}}
	rig.launcher.mu.Unlock()
	rec := rig.deleteConv(t, rig.project, id)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errDeleteHarnessLive.Error()) {
		t.Errorf("delete with a harness up elsewhere = %d %s, want 409 naming the harness", rec.Code, rec.Body)
	}
	out := rig.bulk(t, "idle")
	if out.Body.Deleted != 0 || out.Body.Skipped != 1 || len(out.Body.StoppedIDs) != 0 {
		t.Errorf("bulk with a harness up elsewhere = %+v, want 1 skipped, none stopped here", out.Body)
	}
	if left := rig.leftOf(id); left != "row=1 messages=1 events=1 attachments=0" {
		t.Errorf("after the refused deletes: %s, want all of it", left)
	}
	rig.launcher.mu.Lock()
	rig.launcher.sessionLive = nil
	rig.launcher.liveErr = errors.New("driver down")
	rig.launcher.mu.Unlock()
	if rec := rig.deleteConv(t, rig.project, id); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("delete when the harnesses cannot be listed = %d, want 503: %s", rec.Code, rec.Body)
	}
	rig.launcher.mu.Lock()
	rig.launcher.liveErr = nil
	rig.launcher.mu.Unlock()
	if rec := rig.deleteConv(t, rig.project, id); rec.Code != http.StatusNoContent {
		t.Errorf("delete once the harness is gone = %d, want 204: %s", rec.Code, rec.Body)
	}
}

// TestSessionDeleteManyPartialIsRetryable: a run whose stop outlasts
// the bulk delete's budget is left in place and named in stopped_ids; the
// older one, deleted before the budget ran out, is gone. The held run then
// ends stopped, so a retry by status queued does not list it, which is why
// its id is reported: deleting it by id then succeeds.
func TestSessionDeleteManyPartialIsRetryable(t *testing.T) {
	t.Parallel()
	rig, _, first, second := limitedRig(t)
	rig.api.bulkDeleteBudget = 300 * time.Millisecond
	hold := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(hold) }) }
	t.Cleanup(release)
	held := rig.launcher.all()[2]
	held.mu.Lock()
	held.holdStop = hold
	held.mu.Unlock()
	out := rig.bulk(t, "queued")
	if out.Body.Deleted != 1 || out.Body.Skipped != 1 || !slices.Equal(out.Body.StoppedIDs, []string{second.ID}) {
		t.Fatalf("bulk with one stop held = %+v, want 1 deleted, 1 skipped, stopped_ids [%s]", out.Body, second.ID)
	}
	if left := rig.leftOf(first.ID); left != nothingLeft {
		t.Errorf("the one whose stop was not held: %s", left)
	}
	if left := rig.leftOf(second.ID); !strings.HasPrefix(left, "row=1") {
		t.Errorf("the held one: %s, want it kept", left)
	}
	release()
	waitUntil(t, "the held one stored stopped", func() bool { return rig.storedStatus(second.ID) == SessionStopped })
	if again := rig.bulk(t, "queued"); again.Body.Matched != 0 {
		t.Errorf("retry by status = %+v, want nothing matched (the reason for stopped_ids)", again.Body)
	}
	if rec := rig.deleteConv(t, rig.project, second.ID); rec.Code != http.StatusNoContent {
		t.Errorf("delete of the reported id = %d, want 204: %s", rec.Code, rec.Body)
	}
}

// TestSessionDeleteManyOutlivesItsRequest: a bulk delete whose
// request ends while its runs are still stopping goes on: once they stop
// they are deleted, rather than left stopped and undeleted.
func TestSessionDeleteManyOutlivesItsRequest(t *testing.T) {
	t.Parallel()
	rig, _, first, second := limitedRig(t)
	rig.api.bulkDeleteBudget = 5 * time.Second
	hold := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(hold) }) }
	t.Cleanup(release)
	queued := rig.launcher.all()[1:3]
	for _, s := range queued {
		s.mu.Lock()
		s.holdStop = hold
		s.mu.Unlock()
	}
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodDelete, convPath(ConversationsPath, rig.project, "")+"?status=queued&limit=100", nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	answered := make(chan struct{})
	go func() { rig.h.ServeHTTP(httptest.NewRecorder(), req); close(answered) }()
	waitUntil(t, "both queued harnesses asked to stop", func() bool {
		return queued[0].stopCount() == 1 && queued[1].stopCount() == 1
	})
	cancel()
	time.Sleep(100 * time.Millisecond)
	release()
	waitUntil(t, "both deleted after the request ended", func() bool {
		return rig.leftOf(first.ID) == nothingLeft && rig.leftOf(second.ID) == nothingLeft
	})
	select {
	case <-answered:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("bulk delete did not answer")
	}
}

// TestSessionDeleteManyDryRunNamesWhatItDeletes: a dry run deletes
// nothing and answers matched; a delete with limit set to what the
// confirmation named, min(matched, 100), deletes exactly that many, oldest
// first, even when more match by then. limit outside 1-100 is 422.
func TestSessionDeleteManyDryRunNamesWhatItDeletes(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.grantDelete()
	var ids []string
	for i := 0; i < 140; i++ {
		ids = append(ids, rig.seedStatus(t, SessionIdle))
	}
	dry := rig.bulk(t, "idle&dry_run=true")
	if dry.Body.Matched != 140 || dry.Body.Deleted != 0 || !dry.Body.HasMore {
		t.Fatalf("dry run = %+v, want 140 matched, none deleted, has_more", dry.Body)
	}
	if left := rig.leftOf(ids[0]); !strings.HasPrefix(left, "row=1") {
		t.Fatalf("after the dry run: %s, want everything kept", left)
	}
	named := min(dry.Body.Matched, maxBulkDelete)
	out := rig.bulk(t, fmt.Sprintf("idle&limit=%d", named))
	if out.Body.Deleted != named || out.Body.Deleted != 100 {
		t.Errorf("delete of the oldest %d = %+v, want exactly %d deleted", named, out.Body, named)
	}
	// 40 left; name them, then 2 more match before the delete.
	dry = rig.bulk(t, "idle&dry_run=true")
	if dry.Body.Matched != 40 || dry.Body.HasMore {
		t.Fatalf("second dry run = %+v, want 40 matched", dry.Body)
	}
	late := []string{rig.seedStatus(t, SessionIdle), rig.seedStatus(t, SessionIdle)}
	out = rig.bulk(t, fmt.Sprintf("idle&limit=%d", dry.Body.Matched))
	if out.Body.Deleted != 40 || out.Body.Matched != 42 {
		t.Errorf("delete of the 40 named = %+v, want 40 deleted of 42 matched", out.Body)
	}
	for _, id := range late {
		if left := rig.leftOf(id); !strings.HasPrefix(left, "row=1") {
			t.Errorf("one matching after the confirmation: %s, want it kept", left)
		}
	}
	for _, q := range []string{"limit=0", "limit=101"} {
		rec := rig.do(t, http.MethodDelete, convPath(ConversationsPath, rig.project, "")+"?status=idle&"+q, "")
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("bulk with %s = %d, want 422", q, rec.Code)
		}
	}
}

// TestSessionDeleteManySkipsOneGoneBeforeItsRead: a session
// deleted between the listing and the bulk delete's read of it is gone,
// neither deleted by this call nor skipped.
func TestSessionDeleteManySkipsOneGoneBeforeItsRead(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.grantDelete()
	gone := rig.seedStatus(t, SessionIdle)
	other := rig.seedStatus(t, SessionIdle)
	rig.api.afterDeleteList = func() {
		var cid pgtype.UUID
		_ = cid.Scan(gone)
		rig.db.mu.Lock()
		delete(rig.db.convs, cid)
		rig.db.mu.Unlock()
	}
	out := rig.bulk(t, "idle")
	if out.Body.Deleted != 1 || out.Body.Skipped != 0 || out.Body.Matched != 2 {
		t.Errorf("bulk = %+v, want 2 matched, 1 deleted, none skipped", out.Body)
	}
	if left := rig.leftOf(other); left != nothingLeft {
		t.Errorf("the other: %s", left)
	}
}

// TestSessionDeleteRunHereWithALingeringHarness: a session whose
// run here has just been stopped for the delete is deleted even while the
// driver still lists a harness for it (its pod shutting down): only a
// session with no run here is refused for a live harness.
func TestSessionDeleteRunHereWithALingeringHarness(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.grantDelete()
	c := rig.create(t, "hello")
	waitUntil(t, "prompt sent", func() bool {
		return len(rig.launcher.all()) == 1 && len(rig.launcher.all()[0].promptList()) == 1
	})
	rig.launcher.mu.Lock()
	rig.launcher.extraLive = []string{"harness-terminating"}
	rig.launcher.mu.Unlock()
	if rec := rig.deleteConv(t, rig.project, c.ID); rec.Code != http.StatusNoContent {
		t.Errorf("delete of a run here with its harness still listed = %d, want 204: %s", rec.Code, rec.Body)
	}
	if left := rig.leftOf(c.ID); left != nothingLeft {
		t.Errorf("after the delete: %s", left)
	}
}

// TestSessionDeleteManyNeedsALimit: a bulk delete that is not a dry
// run must name its limit (422 without it, deleting and stopping nothing),
// so a dropped or misspelled dry_run cannot delete 100; a dry run without
// it counts as before.
func TestSessionDeleteManyNeedsALimit(t *testing.T) {
	t.Parallel()
	rig, _, first, second := limitedRig(t)
	idle := rig.seedStatus(t, SessionIdle)
	for _, q := range []string{"?status=queued", "?status=queued&dryrun=true", "?status=idle"} {
		rec := rig.do(t, http.MethodDelete, convPath(ConversationsPath, rig.project, "")+q, "")
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "limit is required") {
			t.Errorf("bulk %s = %d %s, want 422 naming the limit", q, rec.Code, rec.Body)
		}
	}
	for _, id := range []string{first.ID, second.ID, idle} {
		if left := rig.leftOf(id); !strings.HasPrefix(left, "row=1") {
			t.Errorf("%s after the refused deletes: %s, want it kept", id, left)
		}
	}
	for i, s := range rig.launcher.all()[1:3] {
		if n := s.stopCount(); n != 0 {
			t.Errorf("queued harness %d asked to stop %d times by a refused delete", i, n)
		}
	}
	if dry := rig.bulk(t, "queued&dry_run=true"); dry.Body.Matched != 2 || dry.Body.Deleted != 0 {
		t.Errorf("dry run without a limit = %+v, want 2 matched, none deleted", dry.Body)
	}
}

// TestSessionDeleteManyListsHarnessesOnce: a bulk delete asks the
// driver for every live harness in one listing, not once per row, and
// checks each row against it; a row whose harness is in that listing is
// skipped. A listing error answers 503 before anything is stopped or
// deleted.
func TestSessionDeleteManyListsHarnessesOnce(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.grantDelete()
	a, b, c := rig.seedStatus(t, SessionIdle), rig.seedStatus(t, SessionIdle), rig.seedStatus(t, SessionIdle)
	rig.launcher.mu.Lock()
	rig.launcher.sessionLive = map[string][]string{b: {"harness-elsewhere"}}
	rig.launcher.mu.Unlock()
	out := rig.bulk(t, "idle")
	rig.launcher.mu.Lock()
	calls, setCalls := rig.launcher.liveCalls, rig.launcher.liveSetCalls
	rig.launcher.mu.Unlock()
	if setCalls != 1 || calls != 0 {
		t.Errorf("listings = %d whole and %d per row, want 1 and 0", setCalls, calls)
	}
	if out.Body.Deleted != 2 || out.Body.Skipped != 1 {
		t.Errorf("bulk = %+v, want 2 deleted and 1 skipped", out.Body)
	}
	for id, want := range map[string]bool{a: false, b: true, c: false} {
		if kept := strings.HasPrefix(rig.leftOf(id), "row=1"); kept != want {
			t.Errorf("%s kept = %v, want %v", id, kept, want)
		}
	}
}

// TestSessionDeleteManyListingErrorIs503: a bulk delete whose
// harness listing fails answers 503 and neither stops nor deletes anything.
func TestSessionDeleteManyListingErrorIs503(t *testing.T) {
	t.Parallel()
	rig, _, first, second := limitedRig(t)
	idle := rig.seedStatus(t, SessionIdle)
	rig.launcher.mu.Lock()
	rig.launcher.liveSetErr = errors.New("driver down")
	rig.launcher.mu.Unlock()
	rec := rig.do(t, http.MethodDelete, convPath(ConversationsPath, rig.project, "")+"?status=queued,idle&limit=100", "")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "nothing was deleted or stopped") {
		t.Errorf("bulk with the listing down = %d %s, want 503", rec.Code, rec.Body)
	}
	for _, id := range []string{first.ID, second.ID, idle} {
		if left := rig.leftOf(id); !strings.HasPrefix(left, "row=1") {
			t.Errorf("%s after the 503: %s, want it kept", id, left)
		}
	}
	for i, s := range rig.launcher.all()[1:3] {
		if n := s.stopCount(); n != 0 {
			t.Errorf("queued harness %d asked to stop %d times before the 503", i, n)
		}
	}
}

// TestSessionDeleteOutlivesItsRequestOnceStopped: a single delete
// whose request ends after the run has stopped still deletes: its store
// work is detached from the request.
func TestSessionDeleteOutlivesItsRequestOnceStopped(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.grantDelete()
	c := rig.create(t, "hello")
	waitUntil(t, "prompt sent", func() bool {
		return len(rig.launcher.all()) == 1 && len(rig.launcher.all()[0].promptList()) == 1
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rig.api.beforeDelete = func(string) { cancel() }
	req := httptest.NewRequest(http.MethodDelete, convPath(ConversationPath, rig.project, c.ID), nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	answered := make(chan struct{})
	go func() { rig.h.ServeHTTP(httptest.NewRecorder(), req); close(answered) }()
	select {
	case <-answered:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("delete did not answer")
	}
	if left := rig.leftOf(c.ID); left != nothingLeft {
		t.Errorf("after a delete whose request ended once stopped: %s", left)
	}
}

// TestSessionDeleteManyBudgetBoundsTheStoreWork: the bulk budget
// bounds each row's store work too, not only the waits. With the older
// run's stop held past the budget, the newer one (stopped, no wait left)
// is not deleted after the budget either: both are skipped and reported in
// stopped_ids, and the call answers about when the budget ends.
func TestSessionDeleteManyBudgetBoundsTheStoreWork(t *testing.T) {
	t.Parallel()
	rig, _, first, second := limitedRig(t)
	rig.api.bulkDeleteBudget = 300 * time.Millisecond
	hold := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(hold) }) }
	t.Cleanup(release)
	held := rig.launcher.all()[1]
	held.mu.Lock()
	held.holdStop = hold
	held.mu.Unlock()
	start := time.Now()
	out := rig.bulk(t, "queued")
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("bulk took %v, want about the 300ms budget", took)
	}
	if out.Body.Deleted != 0 || out.Body.Skipped != 2 || len(out.Body.StoppedIDs) != 2 {
		t.Errorf("bulk past its budget = %+v, want none deleted and both reported stopped", out.Body)
	}
	for _, id := range []string{first.ID, second.ID} {
		if left := rig.leftOf(id); !strings.HasPrefix(left, "row=1") {
			t.Errorf("%s after the budget ran out: %s, want it kept", id, left)
		}
	}
}

// TestSessionDeleteQueuedWithNoHarness: a session waiting in its
// provider's line has launched no pod (IMM-2438), so a delete, one by id or
// in bulk by status queued, ends it with nothing to stop: its rows go, it
// leaves the line, and the one behind it is next. No pod is ever launched
// for it.
// Kills: a wait that ignores the run's stop leaves the delete waiting for
// the run (the answer times out); a delete that skips the line leaves the
// waiter counted (assertion).
func TestSessionDeleteQueuedWithNoHarness(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.grantDelete()
	one := int32(1)
	rig.limit.Store(&one)
	holder := rig.create(t, "holder")
	waitUntil(t, "holder's turn", func() bool {
		return len(rig.launcher.all()) == 1 && len(rig.launcher.all()[0].promptList()) == 1
	})
	waiting := []Conversation{rig.create(t, "w1"), rig.create(t, "w2"), rig.create(t, "w3")}
	for _, c := range waiting {
		waitUntil(t, "stored queued", func() bool { return rig.storedStatus(c.ID) == SessionQueued })
	}
	key := rig.slotKeyOf(t)
	if running, w := rig.api.runner.slots.counts(key); running != 1 || w != 3 {
		t.Fatalf("slots = %d running, %d waiting; want 1 and 3 (the control)", running, w)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Fatalf("%d pods launched, want only the holder's: the others wait with none", n)
	}
	if rec := rig.deleteConv(t, rig.project, waiting[0].ID); rec.Code != http.StatusNoContent {
		t.Fatalf("delete of a waiting session = %d: %s", rec.Code, rec.Body)
	}
	if left := rig.leftOf(waiting[0].ID); left != nothingLeft {
		t.Errorf("after the delete: %s", left)
	}
	if _, w := rig.api.runner.slots.counts(key); w != 2 {
		t.Errorf("waiting = %d after the delete, want 2", w)
	}
	out := rig.bulk(t, "queued")
	if out.Body.Deleted != 2 || out.Body.Skipped != 0 {
		t.Errorf("bulk delete of the queue = %+v, want 2 deleted", out.Body)
	}
	if _, w := rig.api.runner.slots.counts(key); w != 0 {
		t.Errorf("waiting = %d after the bulk delete, want 0", w)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Errorf("%d pods launched, want only the holder's", n)
	}
	if left := rig.leftOf(holder.ID); !strings.HasPrefix(left, "row=1") {
		t.Errorf("the holder after the deletes: %s, want it kept", left)
	}
}

// seedRunningChild seeds a stopped parent and, below it, a child stored
// running (a resumed sub-agent, IMM-3101), and returns their ids.
func (rig *convAPIRig) seedRunningChild(t *testing.T) (parent, child string) {
	t.Helper()
	parent = rig.seedStatus(t, SessionStopped)
	child = rig.seedStatus(t, SessionRunning)
	rig.db.mu.Lock()
	c := rig.db.convs[mustUUID(t, child)]
	c.ParentSessionID = mustUUID(t, parent)
	rig.db.convs[mustUUID(t, child)] = c
	rig.db.mu.Unlock()
	return parent, child
}

// TestSessionDeleteRefusedWhileASubAgentRuns (IMM-3101): deleting a parent
// removes the sessions below it, so it is refused (409, naming the running
// sub-agent) while one is running or queued, and works once it has stopped.
// Kills: deleting a parent under a resumed child that a person is using.
func TestSessionDeleteRefusedWhileASubAgentRuns(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.grantDelete()
	parent, child := rig.seedRunningChild(t)
	rec := rig.deleteConv(t, rig.project, parent)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "sub-agent still running") {
		t.Fatalf("delete of a parent with a running child = %d %s, want 409 naming the sub-agent", rec.Code, rec.Body)
	}
	for _, id := range []string{parent, child} {
		if left := rig.leftOf(id); !strings.HasPrefix(left, "row=1") {
			t.Errorf("%s after the refused delete: %s, want it kept", id, left)
		}
	}
	rig.setStatus(mustUUID(t, child), SessionStopped)
	if rec := rig.deleteConv(t, rig.project, parent); rec.Code != http.StatusNoContent {
		t.Fatalf("delete once the child stopped = %d %s, want 204", rec.Code, rec.Body)
	}
	for _, id := range []string{parent, child} {
		if left := rig.leftOf(id); !strings.HasPrefix(left, "row=0") {
			t.Errorf("%s after the delete: %s, want it gone", id, left)
		}
	}
}

// TestSessionDeleteManyRefusedWhileASubAgentRuns (IMM-3101): a bulk delete
// skips a parent with a running child and deletes it once the child stopped.
func TestSessionDeleteManyRefusedWhileASubAgentRuns(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.grantDelete()
	parent, child := rig.seedRunningChild(t)
	out := rig.bulk(t, "stopped")
	if out.Body.Deleted != 0 || out.Body.Skipped != 1 {
		t.Errorf("bulk with a running child = %+v, want 0 deleted, 1 skipped", out.Body)
	}
	for _, id := range []string{parent, child} {
		if left := rig.leftOf(id); !strings.HasPrefix(left, "row=1") {
			t.Errorf("%s after the refused bulk delete: %s, want it kept", id, left)
		}
	}
	rig.setStatus(mustUUID(t, child), SessionStopped)
	rig.bulk(t, "stopped")
	for _, id := range []string{parent, child} {
		if left := rig.leftOf(id); !strings.HasPrefix(left, "row=0") {
			t.Errorf("%s after the bulk delete: %s, want it gone", id, left)
		}
	}
}

// TestSessionDeleteRefusesAChildResumedAfterTheCheck (IMM-3101): a child
// resumed after the early read of the running sub-agents, but before the
// delete, is not removed: the delete itself refuses, and the answer is 409
// naming it. Kills: a guard that is only a separate read before the delete.
func TestSessionDeleteRefusesAChildResumedAfterTheCheck(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.grantDelete()
	parent, child := rig.seedRunningChild(t)
	rig.setStatus(mustUUID(t, child), SessionStopped)
	rig.api.beforeDelete = func(string) { rig.setStatus(mustUUID(t, child), SessionRunning) }
	rec := rig.deleteConv(t, rig.project, parent)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "sub-agent still running") {
		t.Fatalf("delete with a child resumed after the check = %d %s, want 409 naming the sub-agent", rec.Code, rec.Body)
	}
	for _, id := range []string{parent, child} {
		if left := rig.leftOf(id); !strings.HasPrefix(left, "row=1") {
			t.Errorf("%s after the refused delete: %s, want it kept", id, left)
		}
	}
}
