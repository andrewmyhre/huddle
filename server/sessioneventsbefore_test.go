package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// seedEventTimes replaces a session's stored events with one per entry
// of minutes: seq i+1 received minutes[i] minutes after a fixed start.
func seedEventTimes(t *testing.T, rig *convAPIRig, id string, minutes []int) {
	t.Helper()
	cid := mustUUID(t, id)
	// The run can still be flushing events when its turn reads as finished.
	// The wait is the measurement: a poll would return at the first count.
	n := rig.db.eventCount(id)
	for settled := time.Now(); time.Since(settled) < 300*time.Millisecond; {
		if c := rig.db.eventCount(id); c != n {
			n, settled = c, time.Now()
		}
		time.Sleep(10 * time.Millisecond)
	}
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	rows := make([]sqlc.SessionEvent, len(minutes))
	for i, m := range minutes {
		rows[i] = sqlc.SessionEvent{SessionID: cid, Seq: int64(i + 1), Kind: "notice",
			ReceivedAt: pgtype.Timestamptz{Time: start.Add(time.Duration(m) * time.Minute), Valid: true},
			Event:      []byte(`{"agent_event":{}}`)}
	}
	rig.db.mu.Lock()
	rig.db.events[cid] = rows
	rig.db.mu.Unlock()
}

func eventsBefore(t *testing.T, rig *convAPIRig, project, id, query string) (int, ListConversationEventsOutput) {
	t.Helper()
	rec := rig.do(t, http.MethodGet, convPath(ConversationEventsPath, project, id)+"?"+query, "")
	var page ListConversationEventsOutput
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &page.Body); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, page
}

func seqsOf(p ListConversationEventsOutput) []int64 {
	out := []int64{}
	for _, e := range p.Body.Events {
		out = append(out, e.Seq)
	}
	return out
}

// eventHistory is nine events: a cluster at minutes 0 to 100, a long idle
// gap, then a busy stretch ending at minute 1200. seq 6 sits at minute 1080,
// exactly 120 minutes before the newest event: the boundary case.
var eventHistory = []int{0, 50, 100, 1000, 1001, 1080, 1130, 1190, 1200}

// TestSessionAPIEventsBeforeWindowAndGap (IMM-2585): the first stretch is
// the last 120 minutes back from the newest event (the event exactly 120
// minutes back is out), the next is anchored on the next older event so the
// idle gap costs one request, and the oldest says nothing is older.
func TestSessionAPIEventsBeforeWindowAndGap(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	seedEventTimes(t, rig, c.ID, eventHistory)
	for _, step := range []struct {
		before    int64
		want      []int64
		older     bool
		wantAfter int64
	}{
		// Anchor seq 9 at 1200, bound 1080: seq 6 at 1080 is out, 7 to 9 in.
		{10, []int64{7, 8, 9}, true, 9},
		// Anchor seq 6 at 1080, bound 960: 4 to 6; seq 3 at 100 is 900 minutes
		// further back, which is the gap.
		{7, []int64{4, 5, 6}, true, 6},
		// Anchor seq 3 at 100, bound -20: everything left.
		{4, []int64{1, 2, 3}, false, 3},
	} {
		code, p := eventsBefore(t, rig, rig.project, c.ID, fmt.Sprintf("before_seq=%d&window_seconds=7200", step.before))
		if code != http.StatusOK {
			t.Fatalf("before_seq=%d = %d", step.before, code)
		}
		if got := seqsOf(p); fmt.Sprint(got) != fmt.Sprint(step.want) {
			t.Errorf("before_seq=%d seqs = %v, want %v", step.before, got, step.want)
		}
		if p.Body.HasOlder != step.older || p.Body.NextAfterSeq != step.wantAfter || p.Body.HasMore {
			t.Errorf("before_seq=%d has_older %v next_after_seq %d has_more %v, want %v %d false",
				step.before, p.Body.HasOlder, p.Body.NextAfterSeq, p.Body.HasMore, step.older, step.wantAfter)
		}
	}
	// Nothing before the first event.
	code, p := eventsBefore(t, rig, rig.project, c.ID, "before_seq=1&window_seconds=7200")
	if code != http.StatusOK || len(p.Body.Events) != 0 || p.Body.HasOlder || p.Body.NextAfterSeq != 0 {
		t.Errorf("before_seq=1 = %d %+v, want 200 and an empty, final stretch", code, p.Body)
	}
	// A wider window takes both clusters of the busy stretch in one go.
	if _, p := eventsBefore(t, rig, rig.project, c.ID, "before_seq=10&window_seconds=14400"); fmt.Sprint(seqsOf(p)) != "[4 5 6 7 8 9]" || !p.Body.HasOlder {
		t.Errorf("window 14400 = %v older %v, want [4 5 6 7 8 9] older", seqsOf(p), p.Body.HasOlder)
	}
}

// TestSessionAPIEventsBeforeCap: a stretch holds at most limit events,
// the newest of it, and has_older is true while the window holds more.
func TestSessionAPIEventsBeforeCap(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	seedEventTimes(t, rig, c.ID, eventHistory)
	_, p := eventsBefore(t, rig, rig.project, c.ID, "before_seq=10&window_seconds=7200&limit=2")
	if got := seqsOf(p); fmt.Sprint(got) != "[8 9]" || !p.Body.HasOlder || p.Body.NextAfterSeq != 9 {
		t.Errorf("limit 2 = %v older %v next %d, want [8 9] older 9", got, p.Body.HasOlder, p.Body.NextAfterSeq)
	}
	// Continuing from the oldest returned is anchored on seq 7 at 1130, so
	// its window (to 1010) holds 6 and 7, and not seq 5.
	_, p = eventsBefore(t, rig, rig.project, c.ID, "before_seq=8&window_seconds=7200&limit=2")
	if got := seqsOf(p); fmt.Sprint(got) != "[6 7]" || !p.Body.HasOlder {
		t.Errorf("continued = %v older %v, want [6 7] older", got, p.Body.HasOlder)
	}
}

// TestSessionAPIEventsBeforeRefusals: the parameters are used together,
// and not with after_seq.
func TestSessionAPIEventsBeforeRefusals(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	for _, q := range []string{"before_seq=5", "window_seconds=60", "before_seq=5&window_seconds=60&after_seq=2", "before_seq=5&window_seconds=604801", "before_seq=-1&window_seconds=60"} {
		if code, _ := eventsBefore(t, rig, rig.project, c.ID, q); code < 400 || code >= 500 {
			t.Errorf("?%s = %d, want a 4xx", q, code)
		}
	}
	// Forward paging is as it was.
	if code, _ := eventsBefore(t, rig, rig.project, c.ID, "after_seq=0&limit=10"); code != http.StatusOK {
		t.Errorf("forward page = %d", code)
	}
}

// TestSessionAPIEventsBeforeScope: the backward form is found only
// through the session's own project, and needs the same permission as the
// forward one.
func TestSessionAPIEventsBeforeScope(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	seedEventTimes(t, rig, c.ID, eventHistory)
	all := grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead)
	for k := range grantsIn(rig.other, convCreate, convRead, msgCreate, msgRead) {
		all[k] = true
	}
	rig.authz.set(all)
	const q = "before_seq=10&window_seconds=7200"
	if code, _ := eventsBefore(t, rig, rig.other, c.ID, q); code != http.StatusNotFound {
		t.Errorf("other project = %d, want 404", code)
	}
	if code, p := eventsBefore(t, rig, rig.project, c.ID, q); code != http.StatusOK || len(p.Body.Events) != 3 {
		t.Errorf("own project = %d with %d events, want 200 and 3", code, len(p.Body.Events))
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate))
	if code, _ := eventsBefore(t, rig, rig.project, c.ID, q); code != http.StatusForbidden {
		t.Errorf("without AgentMessages Read = %d, want 403", code)
	}
}

// TestSessionAPIEventsBeforeByteBudget (IMM-2585): a stretch cut at the
// byte budget keeps the newest events, always at least one, and says more
// are older.
func TestSessionAPIEventsBeforeByteBudget(t *testing.T) {
	// Serial: sets the package variable eventsPageBudget.
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	seedEventTimes(t, rig, c.ID, eventHistory)
	old := eventsPageBudget
	t.Cleanup(func() { eventsPageBudget = old })
	one := len(`{"agent_event":{}}`) + eventEnvelopeBytes
	for _, step := range []struct {
		budget int
		want   string
	}{{1, "[9]"}, {2 * one, "[8 9]"}, {2*one - 1, "[9]"}, {3 * one, "[7 8 9]"}} {
		eventsPageBudget = step.budget
		_, p := eventsBefore(t, rig, rig.project, c.ID, "before_seq=10&window_seconds=7200")
		if got := fmt.Sprint(seqsOf(p)); got != step.want || !p.Body.HasOlder {
			t.Errorf("budget %d = %s older %v, want %s", step.budget, got, p.Body.HasOlder, step.want)
		}
		if p.Body.NextAfterSeq != 9 {
			t.Errorf("budget %d next_after_seq = %d, want 9", step.budget, p.Body.NextAfterSeq)
		}
	}
}

// TestSessionAPIEventsBeforeOutOfOrderEdge: received_at not rising with
// seq at the window's edge. The floor is the newest event by received_at at
// or before the bound, so an event of lower seq but older time, sitting above
// it, is still returned and none is skipped: the stretch is a contiguous seq
// range, which is what lets the next read continue before its oldest seq.
func TestSessionAPIEventsBeforeOutOfOrderEdge(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	// seq 3 was stored with a time before seq 2's. Bound = 1200 - 120 = 1080.
	seedEventTimes(t, rig, c.ID, []int{0, 1000, 500, 1200})
	_, p := eventsBefore(t, rig, rig.project, c.ID, "before_seq=5&window_seconds=7200")
	if got := fmt.Sprint(seqsOf(p)); got != "[3 4]" {
		t.Errorf("out-of-order edge = %s, want [3 4] (floor is seq 2, the newest by time within the bound)", got)
	}
	if !p.Body.HasOlder {
		t.Error("has_older = false, want true: seqs 1 and 2 are stored before seq 3")
	}
}

// seedKindedEvents replaces a session's stored events with one per entry:
// seq i+1, of the kind given, received minutes after a fixed start.
func seedKindedEvents(t *testing.T, rig *convAPIRig, id string, kinds []string, minutes []int) {
	t.Helper()
	seedEventTimes(t, rig, id, minutes)
	cid := mustUUID(t, id)
	rig.db.mu.Lock()
	for i := range rig.db.events[cid] {
		rig.db.events[cid][i].Kind = kinds[i]
	}
	rig.db.mu.Unlock()
}

// TestSessionAPIEventsBeforeSkipsHeartbeats (IMM-2830): a harness that stays
// up stores a heartbeat every few seconds, so a session left running for
// hours ends in thousands of them behind its last message. They are not
// history: counting them filled the newest stretch (the page limit, or the
// window) with events no reader sees, so the thread opened empty and every
// "Load earlier history" returned more heartbeats and still no message.
func TestSessionAPIEventsBeforeSkipsHeartbeats(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	// Three real events at minutes 0 to 2, then a heartbeat every 30 minutes
	// out to minute 720 (seq 4 to 27): the newest 120 minutes hold only
	// heartbeats, and so do the 120 minutes before them, down to the messages.
	kinds := []string{"message", "turn_completed", "usage"}
	minutes := []int{0, 1, 2}
	for m := 30; m <= 720; m += 30 {
		kinds, minutes = append(kinds, "heartbeat"), append(minutes, m)
	}
	seedKindedEvents(t, rig, c.ID, kinds, minutes)
	last := len(kinds)

	// The first read, as the client makes it: before the newest seq.
	_, p := eventsBefore(t, rig, rig.project, c.ID, fmt.Sprintf("before_seq=%d&window_seconds=7200", last+1))
	if got := seqsOf(p); fmt.Sprint(got) != "[1 2 3]" || p.Body.HasOlder {
		t.Errorf("newest stretch = %v older %v, want [1 2 3] with nothing older: the heartbeats are not history", got, p.Body.HasOlder)
	}
	// A page limit that the heartbeats alone would fill (anchor and floor alike):
	// the messages still come back.
	_, p = eventsBefore(t, rig, rig.project, c.ID, fmt.Sprintf("before_seq=%d&window_seconds=7200&limit=2", last+1))
	if got := seqsOf(p); fmt.Sprint(got) != "[2 3]" || !p.Body.HasOlder {
		t.Errorf("limit 2 = %v older %v, want [2 3] and older", got, p.Body.HasOlder)
	}
	// Paging back from the oldest of those reaches seq 1 and ends.
	_, p = eventsBefore(t, rig, rig.project, c.ID, "before_seq=2&window_seconds=7200&limit=2")
	if got := seqsOf(p); fmt.Sprint(got) != "[1]" || p.Body.HasOlder {
		t.Errorf("before 2 = %v older %v, want [1], final", got, p.Body.HasOlder)
	}
	// A heartbeat right behind the cut is skipped too (anchor is a message).
	_, q := eventsBefore(t, rig, rig.project, c.ID, "before_seq=5&window_seconds=7200")
	if got := seqsOf(q); fmt.Sprint(got) != "[1 2 3]" {
		t.Errorf("before 5 = %v, want [1 2 3]", got)
	}
	// The forward read still carries the heartbeats (the stream and the
	// liveness of the harness depend on them).
	rec := rig.do(t, http.MethodGet, convPath(ConversationEventsPath, rig.project, c.ID)+"?after_seq=3&limit=1000", "")
	var fwd ListConversationEventsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &fwd.Body); err != nil || len(fwd.Body.Events) != last-3 {
		t.Errorf("forward read = %d events (err %v), want all %d heartbeats", len(fwd.Body.Events), err, last-3)
	}
}

// TestSessionAPIEventsBeforeHeartbeatsAreNotOlder (IMM-2830): a heartbeat
// stored before the oldest message is not older history, so the client is
// not told to offer "Load earlier history" for a page that would be empty.
func TestSessionAPIEventsBeforeHeartbeatsAreNotOlder(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	seedKindedEvents(t, rig, c.ID, []string{"heartbeat", "heartbeat", "message", "usage"}, []int{0, 1, 2, 3})
	_, p := eventsBefore(t, rig, rig.project, c.ID, "before_seq=5&window_seconds=7200")
	if got := seqsOf(p); fmt.Sprint(got) != "[3 4]" || p.Body.HasOlder {
		t.Errorf("stretch = %v older %v, want [3 4] and nothing older (only heartbeats precede)", got, p.Body.HasOlder)
	}
}

// TestSessionAPIEventsBeforeHeartbeatCannotBeTheFloor (IMM-2830): the floor
// is the newest event by received_at at or before anchor - window, and a
// heartbeat is not a candidate. seq 3 is a heartbeat received at minute 500
// (at or before the bound, 1080) but stored after seq 2, a message received
// at minute 1150 (inside the window). As the floor the heartbeat would cut
// seq 2 off, since the stretch is the seqs above the floor.
func TestSessionAPIEventsBeforeHeartbeatCannotBeTheFloor(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	seedKindedEvents(t, rig, c.ID, []string{"message", "message", "heartbeat", "message"}, []int{0, 1150, 500, 1200})
	_, p := eventsBefore(t, rig, rig.project, c.ID, "before_seq=5&window_seconds=7200")
	if got := seqsOf(p); fmt.Sprint(got) != "[2 4]" {
		t.Errorf("stretch = %v, want [2 4]: a heartbeat at the window's edge must not be the floor", got)
	}
}
