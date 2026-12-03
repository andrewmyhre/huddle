package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-2648: the typed state events of GET .../events/stream?state=true. Each
// test runs with the store poll off (streamPoll an hour), so a frame can only
// come from the connect snapshot or from the wake-up of the change under test.

// stateFrame waits for the next frame of the typed event name, skipping the
// stored events and comments, and fails when none comes within d.
func (s *sseStream) stateFrame(t *testing.T, name string, d time.Duration) sseFrame {
	t.Helper()
	return s.stateFrameWith(t, name, "", d)
}

// stateFrameWith is stateFrame for the first such frame whose data holds want.
func (s *sseStream) stateFrameWith(t *testing.T, name, want string, d time.Duration) sseFrame {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case f, ok := <-s.frames:
			if !ok {
				t.Fatalf("stream closed while waiting for a %s event", name)
			}
			if f.event == name && strings.Contains(f.data, want) {
				if f.id != "" {
					t.Fatalf("%s event has id %q: a typed event must not move Last-Event-ID", name, f.id)
				}
				return f
			}
		case <-deadline:
			t.Fatalf("no %s event holding %q within %s", name, want, d)
		}
	}
}

// drain reads frames until none comes for a while, so what the run is still
// storing has settled and a later frame can only come from the change under
// test (the run wakes the stream itself whenever it stores a batch).
func (s *sseStream) drain() {
	for quiet := false; !quiet; {
		select {
		case <-s.frames:
		case <-time.After(500 * time.Millisecond):
			quiet = true
		}
	}
}

// noStateFrame fails when a typed event name arrives within d.
func (s *sseStream) noStateFrame(t *testing.T, name string, d time.Duration) {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case f, ok := <-s.frames:
			if !ok {
				return
			}
			if f.event == name {
				t.Fatalf("unexpected %s event: %s", name, f.data)
			}
		case <-deadline:
			return
		}
	}
}

// stateRig is a session whose first turn never completes, so it stays
// running here, with an open state stream whose connect snapshot is drained.
func stateRig(t *testing.T) (*convAPIRig, string, *sseStream) {
	t.Helper()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.api.streamPoll, rig.api.streamHeartbeat = time.Hour, time.Hour
	rig.api.fileAccess = ProjectFileAccess{Authorizer: rig.authz, Roles: roleTable{}}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch))
	srv := streamServer(t, rig)
	c := rig.create(t, "first")
	s := rig.openStream(t, srv, rig.project, c.ID, "?state=true", nil)
	for _, name := range []string{"conversation", "messages", "queue"} {
		s.stateFrame(t, name, loadFactor*5*time.Second)
	}
	s.drain()
	return rig, c.ID, s
}

// TestStreamStateOnConnect: a stream opened with state=true sends the
// session row with its view, the messages and the queue signature once,
// none with an id; without state=true it sends none of them.
func TestStreamStateOnConnect(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.api.streamPoll, rig.api.streamHeartbeat = time.Hour, time.Hour
	rig.api.fileAccess = ProjectFileAccess{Authorizer: rig.authz, Roles: roleTable{}}
	srv := streamServer(t, rig)
	c := rig.create(t, "first")

	s := rig.openStream(t, srv, rig.project, c.ID, "?state=true", nil)
	var conv struct {
		Conversation Conversation `json:"conversation"`
		View         *LabView     `json:"view"`
	}
	if err := json.Unmarshal([]byte(s.stateFrame(t, "conversation", loadFactor*5*time.Second).data), &conv); err != nil {
		t.Fatal(err)
	}
	if conv.Conversation.ID != c.ID || conv.Conversation.Status != SessionRunning || conv.View == nil {
		t.Errorf("session frame = %+v view %v, want the running row and its live view", conv.Conversation, conv.View)
	}
	var msgs struct {
		Messages []ConversationMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(s.stateFrame(t, "messages", loadFactor*5*time.Second).data), &msgs); err != nil {
		t.Fatal(err)
	}
	if len(msgs.Messages) != 1 || msgs.Messages[0].Message != "first" {
		t.Errorf("messages frame = %+v, want the first message", msgs.Messages)
	}
	if q := s.stateFrame(t, "queue", loadFactor*5*time.Second).data; !strings.Contains(q, `"sig":"`) {
		t.Errorf("queue frame = %s, want a sig", q)
	}

	plain := rig.openStream(t, srv, rig.project, c.ID, "", nil)
	for _, name := range []string{"conversation", "messages", "queue"} {
		plain.noStateFrame(t, name, 300*time.Millisecond)
	}
}

// TestStreamStateRenameArrivesWithoutAPoll: a rename reaches an open stream
// as a session event carrying the new title.
func TestStreamStateRenameArrivesWithoutAPoll(t *testing.T) {
	t.Parallel()
	rig, id, s := stateRig(t)
	if code, _ := rig.rename(t, id, renameBody("Fix the build")); code != http.StatusOK {
		t.Fatalf("rename = %d", code)
	}
	s.stateFrameWith(t, "conversation", `"title":"Fix the build"`, loadFactor*5*time.Second)
}

// TestStreamStateMessageArrivesWithoutAPoll: a message sent while the turn
// runs (another participant's, as far as this stream knows) arrives as a
// messages event.
func TestStreamStateMessageArrivesWithoutAPoll(t *testing.T) {
	t.Parallel()
	rig, id, s := stateRig(t)
	if rec := rig.send(t, id, "second"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	s.stateFrameWith(t, "messages", `"message":"second"`, loadFactor*5*time.Second)
}

// TestStreamStateQueueChangeArrivesWithoutAPoll: a change to the queued
// messages arrives as a queue event with a new sig, and a wake-up that
// changes nothing sends none. The store is written directly: the fake
// harness takes a message in at once, so no route leaves one queued here.
func TestStreamStateQueueChangeArrivesWithoutAPoll(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.streamPoll, rig.api.streamHeartbeat = time.Hour, time.Hour
	rig.api.fileAccess = ProjectFileAccess{Authorizer: rig.authz, Roles: roleTable{}}
	srv := streamServer(t, rig)
	id, cid := rig.seededSession(t, 0)
	queue := func(n int, queued bool) {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		rig.db.messages[cid] = append(rig.db.messages[cid], sqlc.SessionMessage{
			SessionID: cid, N: int32(n), PromptID: fmt.Sprintf("conv-%s-%d", id, n), Prompt: fmt.Sprintf("m%d", n),
			CreatedBy: "u1", SentAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, Queued: queued,
		})
	}
	queue(1, false)
	s := rig.openStream(t, srv, rig.project, id, "?state=true", nil)
	first := s.stateFrame(t, "queue", loadFactor*5*time.Second).data

	rig.api.wakeStream(id)
	s.noStateFrame(t, "queue", 300*time.Millisecond)

	queue(2, true)
	rig.api.wakeStream(id)
	if second := s.stateFrame(t, "queue", loadFactor*5*time.Second).data; second == first {
		t.Errorf("queue frame did not change after a message was queued: %s", second)
	}

	// A message the agent already took in is not in the queue: no queue event.
	queue(3, false)
	rig.api.wakeStream(id)
	s.noStateFrame(t, "queue", 300*time.Millisecond)
}

// TestStreamStateStatusChangeArrivesBeforeEnd: a stop reaches the stream as a
// session event with the new status, ahead of the end event.
func TestStreamStateStatusChangeArrivesBeforeEnd(t *testing.T) {
	t.Parallel()
	rig, id, s := stateRig(t)
	if rec := rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, id), ""); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d: %s", rec.Code, rec.Body)
	}
	// Every typed event until end: the stopped row, and the queue read again (its flags follow the status).
	names, stopped := map[string]bool{}, false
	for {
		f := s.nextEvent(t, "end")
		if f.event == "end" {
			break
		}
		names[f.event] = true
		if f.event == "conversation" && strings.Contains(f.data, `"status":"stopped"`) {
			stopped = true
		}
	}
	if !stopped || !names["queue"] {
		t.Errorf("before end: stopped row %v, queue event %v; want both", stopped, names["queue"])
	}
}

// TestStreamStateUnchangedSendsNothing: a wake-up with nothing changed sends
// no typed event, so a wake-up per stored batch does not resend the messages.
func TestStreamStateUnchangedSendsNothing(t *testing.T) {
	t.Parallel()
	rig, id, s := stateRig(t)
	rig.api.wakeStream(id)
	for _, name := range []string{"conversation", "messages", "queue"} {
		s.noStateFrame(t, name, 300*time.Millisecond)
	}
}

// TestStreamStateKeepsLastEventID: a reconnect with Last-Event-ID resumes the
// stored events after it and gets the state again, since it may have missed
// any change.
func TestStreamStateKeepsLastEventID(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.api.streamPoll, rig.api.streamHeartbeat = time.Hour, time.Hour
	rig.api.fileAccess = ProjectFileAccess{Authorizer: rig.authz, Roles: roleTable{}}
	srv := streamServer(t, rig)
	c := rig.create(t, "first")
	rig.waitTurnStartedStored(t, c.ID)
	s := rig.openStream(t, srv, rig.project, c.ID, "?state=true", map[string]string{"Last-Event-ID": "1"})
	// The three typed events (no id) and the stored events after seq 1 (each with its id) in one pass.
	typed, firstID := map[string]bool{}, ""
	for len(typed) < 3 || firstID == "" {
		f := s.nextEvent(t, "state and a stored event")
		switch {
		case f.event == "conversation" || f.event == "messages" || f.event == "queue":
			if f.id != "" {
				t.Fatalf("%s event has id %q", f.event, f.id)
			}
			typed[f.event] = true
		case f.id != "" && firstID == "":
			firstID = f.id
		}
	}
	if firstID != "2" {
		t.Fatalf("first stored event id = %q after Last-Event-ID 1, want 2", firstID)
	}
}

// waitTurnStartedStored waits until the session has stored at least two events.
func (rig *convAPIRig) waitTurnStartedStored(t *testing.T, id string) {
	t.Helper()
	waitUntil(t, "two events stored", func() bool { return len(rig.storedSeqs(t, id)) >= 2 })
}

// TestRenameWakesTheStreamAtOnce: a rename wakes the session's streams
// by the time it returns. The session has no run here, so nothing else
// can have woken it, and the check does not wait.
func TestRenameWakesTheStreamAtOnce(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, convPatch))
	id, cid := rig.seededSession(t, 0)
	rig.db.mu.Lock()
	c := rig.db.convs[cid]
	c.CreatedBy = testSub
	rig.db.convs[cid] = c
	rig.db.mu.Unlock()
	sub := rig.api.runner.broker.subscribe(id)
	defer sub.close()
	if code, _ := rig.rename(t, id, renameBody("Fix the build")); code != http.StatusOK {
		t.Fatalf("rename = %d", code)
	}
	select {
	case <-sub.C:
	default:
		t.Fatal("a rename did not wake the session's streams")
	}
}

// TestStreamStateNeedsSessionsRead: state=true needs AgentConversations:
// Read besides AgentMessages: Read, when it opens and on every re-check.
func TestStreamStateNeedsSessionsRead(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.streamPoll = time.Hour
	rig.api.streamHeartbeat = 20 * time.Millisecond
	rig.api.fileAccess = ProjectFileAccess{Authorizer: rig.authz, Roles: roleTable{}}
	srv := streamServer(t, rig)
	id, _ := rig.seededSession(t, 1)

	rig.authz.set(grantsIn(rig.project, msgRead))
	if s := rig.openStream(t, srv, rig.project, id, "?state=true", nil); s.resp.StatusCode != http.StatusForbidden {
		t.Errorf("state=true without Sessions: Read = %d, want 403", s.resp.StatusCode)
	}
	plain := rig.openStream(t, srv, rig.project, id, "", nil)
	if plain.resp.StatusCode != http.StatusOK {
		t.Fatalf("events stream without Sessions: Read = %d, want 200", plain.resp.StatusCode)
	}
	plain.close()

	rig.authz.set(grantsIn(rig.project, msgRead, convRead))
	s := rig.openStream(t, srv, rig.project, id, "?state=true", nil)
	if s.resp.StatusCode != http.StatusOK {
		t.Fatalf("state=true with Sessions: Read = %d, want 200", s.resp.StatusCode)
	}
	s.stateFrame(t, "conversation", loadFactor*5*time.Second)
	rig.authz.set(grantsIn(rig.project, msgRead))
	if got := s.expectErrorFrame(t); got != `{"reason":"unauthorized","retry":false}` {
		t.Errorf("Sessions: Read withdrawn: error = %s", got)
	}
}
