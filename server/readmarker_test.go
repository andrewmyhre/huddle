package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// The read marker and the unread state of the Sessions dashboard (IMM-2505)
// through the real router, the real role definitions for the listing, and
// the session rig's in-memory store. The SQL itself, including every
// term of the unread test, is tested against Postgres in
// db/readmarker_test.go.

const otherSub = "100000000000000000002"
const otherSessionID = "0000000000000000000000000000000000000000000000000000000000000002"

// asOther adds a second signed-in person to the rig and returns a request
// function that acts as them.
func (rig *activityRig) asOther(t *testing.T) func(method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rig.sessions.mu.Lock()
	rig.sessions.data[otherSessionID] = map[string]string{sessionSub: otherSub, sessionName: "Other", sessionEmail: "o@example.com"}
	rig.sessions.mu.Unlock()
	return func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: otherSessionID})
		rig.h.ServeHTTP(rec, req)
		return rec
	}
}

// events stores events of the given kinds for session id, numbered
// from 1.
func (rig *activityRig) events(id string, kinds ...string) {
	cid := mustUUIDNoT(id)
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	base := int64(len(rig.db.events[cid]))
	for i, k := range kinds {
		rig.db.events[cid] = append(rig.db.events[cid], sqlc.SessionEvent{
			SessionID: cid, Seq: base + int64(i) + 1, Kind: k, Event: []byte(`{}`),
		})
	}
}

func mustUUIDNoT(s string) pgtype.UUID {
	var u pgtype.UUID
	if err := u.Scan(s); err != nil {
		panic(err)
	}
	return u
}

func (rig *activityRig) markPath(id string) string {
	return convPath(ConversationReadPath, rig.project, id)
}

func (rig *activityRig) mark(t *testing.T, do func(method, path, body string) *httptest.ResponseRecorder, id string, seq int64) int64 {
	t.Helper()
	rec := do(http.MethodPut, rig.markPath(id), fmt.Sprintf(`{"seq":%d}`, seq))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT read seq %d = %d: %s", seq, rec.Code, rec.Body)
	}
	var out MarkConversationReadOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Seq
}

func (rig *activityRig) selfDo(t *testing.T) func(method, path, body string) *httptest.ResponseRecorder {
	return func(method, path, body string) *httptest.ResponseRecorder { return rig.do(t, method, path, body) }
}

func unreadOf(ss []ActivitySession, id string) bool {
	for _, s := range ss {
		if s.ID == id {
			return s.Unread
		}
	}
	panic("session not listed: " + id)
}

// TestReadMarkerOnlyMovesForward: the marker advances to the seq sent, a
// smaller one changes nothing and answers the stored marker, and one past
// the last stored event is capped at it so it cannot hide events to come.
func TestReadMarkerOnlyMovesForward(t *testing.T) {
	rig := newActivityRig(t, nil)
	id := rig.stored(t, rig.project, SessionIdle, "m", activityT0)
	rig.events(id, "message", "message", "message", "message", "message")
	me := rig.selfDo(t)
	for _, c := range []struct{ send, want int64 }{
		{2, 2},  // first write
		{4, 4},  // forward
		{3, 4},  // back: no change
		{0, 4},  // zero: no change
		{99, 5}, // past the end: capped at the last event
		{1, 5},
	} {
		if got := rig.mark(t, me, id, c.send); got != c.want {
			t.Errorf("seq %d: marker = %d, want %d", c.send, got, c.want)
		}
	}
	// An event stored after the cap is unread: the marker did not outrun it.
	rig.events(id, "message")
	if !unreadOf(rig.list(t, ""), id) {
		t.Error("an event stored after a capped marker is not unread")
	}
}

// TestReadMarkerIsPerPerson: one person's marker changes nothing for another.
func TestReadMarkerIsPerPerson(t *testing.T) {
	rig := newActivityRig(t, nil)
	id := rig.stored(t, rig.project, SessionIdle, "m", activityT0)
	rig.events(id, "message", "turn_completed")
	other := rig.asOther(t)
	otherList := func() []ActivitySession {
		rec := other(http.MethodGet, ActivityPath, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("other GET = %d: %s", rec.Code, rec.Body)
		}
		var out ListActivityOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
		return out.Body.Sessions
	}
	// The other person reads nothing in this rig's listing (the rig binds
	// only testSub), so ask the store for their view directly as well.
	rig.mark(t, rig.selfDo(t), id, 2)
	if unreadOf(rig.list(t, ""), id) {
		t.Fatal("the caller's own marker leaves the session unread for the caller")
	}
	if len(otherList()) != 0 {
		t.Fatal("the other person lists the caller's project without a binding")
	}
	rig.db.mu.Lock()
	otherUnread := rig.db.unreadLocked(otherSub, mustUUIDNoT(id))
	callerUnread := rig.db.unreadLocked(testSub, mustUUIDNoT(id))
	rig.db.mu.Unlock()
	if !otherUnread || callerUnread {
		t.Errorf("unread for other %v, for caller %v; want true, false", otherUnread, callerUnread)
	}
	// And the other person marking does not move the caller's marker.
	rig.events(id, "message")
	if got := rig.mark(t, other, id, 3); got != 3 {
		t.Fatalf("other marker = %d, want 3", got)
	}
	if !unreadOf(rig.list(t, ""), id) {
		t.Error("another person's marker cleared the caller's unread")
	}
}

// TestUnreadInTheListing: unread is true when a content event is after the
// marker, false for a session with only heartbeat-like events or none,
// and absent from the JSON when false.
func TestUnreadInTheListing(t *testing.T) {
	rig := newActivityRig(t, nil)
	none := rig.stored(t, rig.project, SessionIdle, "m", activityT0)
	quiet := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(time.Minute))
	rig.events(quiet, "hello", "heartbeat", "usage", "state_changed")
	loud := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(2*time.Minute))
	rig.events(loud, "heartbeat", "message")
	for _, kind := range unreadKinds {
		id := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(3*time.Minute))
		rig.events(id, "heartbeat", kind)
		if !unreadOf(rig.list(t, ""), id) {
			t.Errorf("a %s event after the marker is not unread", kind)
		}
	}
	got := rig.list(t, "")
	if unreadOf(got, none) || unreadOf(got, quiet) || !unreadOf(got, loud) {
		t.Errorf("unread: none %v quiet %v loud %v; want false false true", unreadOf(got, none), unreadOf(got, quiet), unreadOf(got, loud))
	}
	// Marked up to the message (seq 2): read.
	rig.mark(t, rig.selfDo(t), loud, 2)
	if unreadOf(rig.list(t, ""), loud) {
		t.Error("still unread after the marker passed the message")
	}
	// The wire form: absent when false, true when true.
	raw := rig.do(t, http.MethodGet, ActivityPath+"?session_id="+loud, "").Body.String()
	if strings.Contains(raw, `"unread"`) {
		t.Errorf("a read row carries unread: %s", raw)
	}
	raw = rig.do(t, http.MethodGet, ActivityPath+"?session_id="+quiet, "").Body.String()
	if strings.Contains(raw, `"unread"`) {
		t.Errorf("a row with no content events carries unread: %s", raw)
	}
	rig.events(loud, "message")
	raw = rig.do(t, http.MethodGet, ActivityPath+"?session_id="+loud, "").Body.String()
	if !strings.Contains(raw, `"unread":true`) {
		t.Errorf("an unread row lacks unread:true: %s", raw)
	}
}

// fourState is the dashboard's state of a row, from the response alone.
func fourState(s ActivitySession) string {
	switch {
	case s.Waiting || s.Attention:
		return "needs input"
	case s.State == SessionRunning || s.State == SessionQueued:
		return "working"
	case s.State == SessionIdle && s.Unread:
		return "idle, unread"
	case s.State == SessionIdle:
		return "idle"
	}
	return "other:" + s.State
}

// TestSessionsListCarriesTheFourStates: one default call lists open
// sessions in all four states, and leaves out the ended ones.
func TestSessionsListCarriesTheFourStates(t *testing.T) {
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.create(t, "go")
	s := rig.liveSession(t)
	l := newLiveTree()
	l.start(t, "main", "", "root", 0)
	l.set(t, "main", harnessv1.AgentState_AWAITING_PERMISSION, 7*time.Second)
	l.permission(t, "main", "r1", "Bash", `{"command":"go test"}`, 8*time.Second)
	s.mu.Lock()
	s.view = l.view(activityT0.Add(9*time.Second), activityT0.Add(9*time.Second))
	s.mu.Unlock()

	working := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	queued := rig.stored(t, rig.project, SessionQueued, "m", activityT0.Add(time.Minute))
	unread := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(2*time.Minute))
	rig.events(unread, "message")
	read := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(3*time.Minute))
	rig.events(read, "message")
	rig.mark(t, rig.selfDo(t), read, 1)
	for _, st := range []string{SessionFailed, SessionInterrupted, SessionStopped} {
		rig.stored(t, rig.project, st, "m", activityT0)
	}

	got := map[string]string{}
	for _, s := range rig.list(t, "") {
		got[s.ID] = fourState(s)
	}
	want := map[string]string{working: "working", queued: "working", unread: "idle, unread", read: "idle"}
	waiting := 0
	for id, st := range got {
		if st == "needs input" {
			waiting++
			continue
		}
		if want[id] != st {
			t.Errorf("session %s: %q, want %q", id, st, want[id])
		}
		delete(want, id)
	}
	if waiting != 1 || len(want) != 0 || len(got) != 5 {
		t.Errorf("needs input %d, unmatched %v, listed %d; want 1, none, 5 (failed, interrupted, stopped are not open)", waiting, want, len(got))
	}
}

// TestSessionsOpenStatusesUseTheOpenQuery: the default and the explicit
// running,queued,idle set (in any order) are read by ListOpenActivity, whose
// constant statuses keep the generic plan on the status index.
func TestSessionsOpenStatusesUseTheOpenQuery(t *testing.T) {
	rig := newActivityRig(t, nil)
	for _, c := range []struct {
		query string
		open  int
	}{
		{"", 1}, {"?status=idle,queued,running", 1}, {"?status=running,queued,idle", 1},
		{"?status=running,queued", 0}, {"?status=running,idle", 0}, {"?status=running,queued,idle,failed", 0},
		{"?status=idle", 0}, {"?status=running,idle,idle", 0},
	} {
		rig.db.mu.Lock()
		rig.db.openActivity = 0
		rig.db.mu.Unlock()
		rig.list(t, c.query)
		rig.db.mu.Lock()
		got := rig.db.openActivity
		rig.db.mu.Unlock()
		if got != c.open {
			t.Errorf("GET %q: ListOpenActivity called %d times, want %d", c.query, got, c.open)
		}
	}
}

// TestReadMarkerGuards: the route needs AgentConversations: Read, answers
// 404 for another project's session and a bad id, 422 for a negative
// seq, 401 anonymous, 403 to a project token, 500 when the store fails.
func TestReadMarkerGuards(t *testing.T) {
	rig := newActivityRig(t, nil)
	id := rig.stored(t, rig.project, SessionIdle, "m", activityT0)
	rig.events(id, "message")
	body := `{"seq":1}`

	rig.authz.set(grantsIn(rig.project, msgRead))
	if rec := rig.do(t, http.MethodPut, rig.markPath(id), body); rec.Code != http.StatusForbidden {
		t.Errorf("without AgentSessions: Read = %d, want 403", rec.Code)
	}
	rig.authz.set(grantsIn(rig.project, convRead))
	if rec := rig.do(t, http.MethodPut, rig.markPath(id), body); rec.Code != http.StatusOK {
		t.Errorf("with AgentSessions: Read = %d, want 200: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodPut, convPath(ConversationReadPath, rig.other, id), body); rec.Code != http.StatusForbidden {
		t.Errorf("a project without the grant = %d, want 403", rec.Code)
	}
	foreign := rig.stored(t, rig.other, SessionIdle, "m", activityT0)
	if rec := rig.do(t, http.MethodPut, rig.markPath(foreign), body); rec.Code != http.StatusNotFound {
		t.Errorf("another project's session under this project = %d, want 404", rec.Code)
	}
	rig.authz.set(grantsIn(rig.project, convRead))
	if rec := rig.do(t, http.MethodPut, rig.markPath("00000000-0000-4000-8000-000000000000"), body); rec.Code != http.StatusNotFound {
		t.Errorf("unknown session = %d, want 404", rec.Code)
	}
	if rec := rig.do(t, http.MethodPut, rig.markPath(id), `{"seq":-1}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("negative seq = %d, want 422", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPut, rig.markPath(id), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	rig.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous = %d, want 401", rec.Code)
	}
	secret := rig.mintRole(t, rig.project, "tok", db.AgentClientRole)
	if rec := rig.doBearer(t, "Bearer "+secret, false, http.MethodPut, rig.markPath(id), body); rec.Code != http.StatusForbidden {
		t.Errorf("project token = %d, want 403: %s", rec.Code, rec.Body)
	}
	rig.db.mu.Lock()
	rig.db.failRead = true
	rig.db.mu.Unlock()
	if rec := rig.do(t, http.MethodPut, rig.markPath(id), body); rec.Code != http.StatusInternalServerError {
		t.Errorf("store down = %d, want 500", rec.Code)
	}
}

// TestReadMarkerOwnOnly: a caller who holds ReadOwn marks only its own
// sessions; another's answers 404 and writes nothing.
func TestReadMarkerOwnOnly(t *testing.T) {
	rig := newActivityRig(t, nil)
	id := rig.stored(t, rig.project, SessionIdle, "m", activityT0) // created by "sub-idle"
	rig.events(id, "message")
	ctx := noteRequestSession(noteOwnOnly(context.Background()), &Session{UserID: testSub})
	in := &MarkConversationReadInput{ProjectID: rig.project, SessionID: id}
	in.Body.Seq = 1
	if _, err := rig.api.MarkRead(ctx, in); errStatus(err) != http.StatusNotFound {
		t.Fatalf("ReadOwn marking another's session = %v, want 404", err)
	}
	if len(rig.db.reads) != 0 {
		t.Fatalf("a refused mark wrote %v", rig.db.reads)
	}
	cid := mustUUIDNoT(id)
	rig.db.mu.Lock()
	row := rig.db.convs[cid]
	row.CreatedBy = testSub
	rig.db.convs[cid] = row
	rig.db.mu.Unlock()
	if out, err := rig.api.MarkRead(ctx, in); err != nil || out.Body.Seq != 1 {
		t.Fatalf("ReadOwn marking its own = %+v, %v; want seq 1", out, err)
	}
}
