package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-2658: the messages event of ?state=true&delta=true sends the list once,
// then only the messages that changed.

func deltaMessages(n int, reply string) []ConversationMessage {
	out := make([]ConversationMessage, n)
	for i := range out {
		out[i] = ConversationMessage{N: i + 1, PromptID: fmt.Sprintf("p%d", i+1), Message: fmt.Sprintf("m%d", i+1), Reply: reply}
	}
	return out
}

type deltaFrame struct {
	V        int64                 `json:"v"`
	Prev     int64                 `json:"prev"`
	Messages []ConversationMessage `json:"messages"`
}

func frameOf(t *testing.T, event string, payload any) (string, deltaFrame, int) {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var f deltaFrame
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return event, f, len(b)
}

// TestMessageFrameSequencing: the first call is the full list at v 1, a change
// to one message is a delta holding only that message at v 2 applying to v 1,
// no change is no frame and does not move v, a new message is a delta, and a
// message that vanished sends the full list again.
func TestMessageFrameSequencing(t *testing.T) {
	t.Parallel()
	st := &streamState{delta: true}
	msgs := deltaMessages(5, "")

	e, p := st.messageFrame(msgs)
	e, f, _ := frameOf(t, e, p)
	if e != "messages" || f.V != 1 || len(f.Messages) != 5 {
		t.Fatalf("first frame = %s v%d with %d messages, want messages v1 with 5", e, f.V, len(f.Messages))
	}

	if e, _ := st.messageFrame(msgs); e != "" {
		t.Fatalf("unchanged list sent %s", e)
	}

	msgs[2].Reply = "done"
	e, p = st.messageFrame(msgs)
	e, f, _ = frameOf(t, e, p)
	if e != "messages_delta" || f.V != 2 || f.Prev != 1 || len(f.Messages) != 1 || f.Messages[0].N != 3 || f.Messages[0].Reply != "done" {
		t.Fatalf("change frame = %s v%d prev%d %+v, want a delta v2 prev1 holding message 3 only", e, f.V, f.Prev, f.Messages)
	}

	msgs = append(msgs, ConversationMessage{N: 6, PromptID: "p6", Message: "m6"})
	e, p = st.messageFrame(msgs)
	e, f, _ = frameOf(t, e, p)
	if e != "messages_delta" || f.V != 3 || f.Prev != 2 || len(f.Messages) != 1 || f.Messages[0].N != 6 {
		t.Fatalf("append frame = %s v%d prev%d %+v, want a delta v3 prev2 holding message 6", e, f.V, f.Prev, f.Messages)
	}

	e, p = st.messageFrame(msgs[:4])
	e, f, _ = frameOf(t, e, p)
	if e != "messages" || f.V != 4 || len(f.Messages) != 4 {
		t.Fatalf("shrink frame = %s v%d with %d messages, want the full list v4", e, f.V, len(f.Messages))
	}
}

// TestMessageFrameSize: for a 200-message session with 20 KiB replies, one
// change sends a frame under 1% of the full list's size.
func TestMessageFrameSize(t *testing.T) {
	t.Parallel()
	st := &streamState{delta: true}
	msgs := deltaMessages(200, strings.Repeat("x", 20<<10))
	e, p := st.messageFrame(msgs)
	_, _, full := frameOf(t, e, p)
	msgs[199].Success = new(bool)
	e, p = st.messageFrame(msgs)
	e, f, delta := frameOf(t, e, p)
	if e != "messages_delta" || len(f.Messages) != 1 {
		t.Fatalf("frame = %s with %d messages, want a one-message delta", e, len(f.Messages))
	}
	t.Logf("200 messages: full frame %d bytes, one-message delta %d bytes (%.2f%%)", full, delta, 100*float64(delta)/float64(full))
	if delta*100 >= full {
		t.Errorf("delta frame is %d bytes against a full %d: over 1%%", delta, full)
	}
}

// TestStreamDeltaFrames: on the wire a delta stream sends the full list on
// connect, then a messages_delta with only the new message, with no id; a
// second connection (a reconnect after a gap) starts again with the full list
// at v 1; a stream without delta=true still gets whole lists.
func TestStreamDeltaFrames(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.streamPoll, rig.api.streamHeartbeat = time.Hour, time.Hour
	rig.api.fileAccess = ProjectFileAccess{Authorizer: rig.authz, Roles: roleTable{}}
	srv := streamServer(t, rig)
	id, cid := rig.seededSession(t, 0)
	add := func(n int) {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		rig.db.messages[cid] = append(rig.db.messages[cid], sqlc.SessionMessage{
			SessionID: cid, N: int32(n), PromptID: fmt.Sprintf("conv-%s-%d", id, n), Prompt: fmt.Sprintf("m%d", n),
			CreatedBy: "u1", SentAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
	}
	add(1)
	add(2)
	d := time.Duration(loadFactor) * 5 * time.Second

	s := rig.openStream(t, srv, rig.project, id, "?state=true&delta=true", nil)
	var full deltaFrame
	if err := json.Unmarshal([]byte(s.stateFrame(t, "messages", d).data), &full); err != nil {
		t.Fatal(err)
	}
	if full.V != 1 || len(full.Messages) != 2 {
		t.Fatalf("connect frame = v%d with %d messages, want v1 with 2", full.V, len(full.Messages))
	}

	add(3)
	rig.api.wakeStream(id)
	var delta deltaFrame
	if err := json.Unmarshal([]byte(s.stateFrame(t, "messages_delta", d).data), &delta); err != nil {
		t.Fatal(err)
	}
	if delta.V != 2 || delta.Prev != 1 || len(delta.Messages) != 1 || delta.Messages[0].N != 3 {
		t.Fatalf("delta frame = v%d prev%d %+v, want v2 prev1 holding message 3", delta.V, delta.Prev, delta.Messages)
	}
	s.noStateFrame(t, "messages", 300*time.Millisecond)

	again := rig.openStream(t, srv, rig.project, id, "?state=true&delta=true", nil)
	var re deltaFrame
	if err := json.Unmarshal([]byte(again.stateFrame(t, "messages", d).data), &re); err != nil {
		t.Fatal(err)
	}
	if re.V != 1 || len(re.Messages) != 3 {
		t.Fatalf("reconnect frame = v%d with %d messages, want v1 with all 3", re.V, len(re.Messages))
	}

	plain := rig.openStream(t, srv, rig.project, id, "?state=true", nil)
	plain.stateFrame(t, "messages", d)
	add(4)
	rig.api.wakeStream(id)
	var all struct {
		Messages []ConversationMessage `json:"messages"`
		V        *int64                `json:"v"`
	}
	if err := json.Unmarshal([]byte(plain.stateFrameWith(t, "messages", `"m4"`, d).data), &all); err != nil {
		t.Fatal(err)
	}
	if len(all.Messages) != 4 || all.V != nil {
		t.Errorf("stream without delta = %d messages, v %v, want the whole list and no v", len(all.Messages), all.V)
	}
}
