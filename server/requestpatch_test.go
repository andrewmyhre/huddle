package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// These tests cover "process next" (IMM-2025): a queued message goes to the
// top of its session's queue, and the session's wait for a
// provider slot moves to the front of the provider's line. The order is
// stored, so a resume keeps it.

// waitingOn starts a session on provider that waits for a slot: one
// turn of another session holds the provider's only slot.
func waitingOn(t *testing.T, rig *convRig, first string, provider pgtype.UUID, one *int32, wantWaiting int) *sessionRun {
	t.Helper()
	r := rig.startOn(t, first, provider, one)
	waitUntil(t, "the session waits for the slot", func() bool {
		_, waiting := rig.runner.slots.counts(uuidString(provider))
		return waiting == wantWaiting
	})
	return r
}

func sentIDs(s *fakeLabSession) []string {
	var ids []string
	for _, p := range s.promptList() {
		ids = append(ids, strings.SplitN(p, "|", 2)[0])
	}
	return ids
}

// TestProcessNextOrdersASessionsQueue: messages 1, 2 and 3 wait for a
// slot; moving 3 and then 2 to the top sends 2, 3, 1 once the slot is free,
// writes each move once with the generation it ran under, and a repeat
// writes nothing.
func TestProcessNextOrdersASessionsQueue(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	a := rig.startOn(t, "a", provider, &one)
	rig.waitTurnStarted(t)
	b := waitingOn(t, rig, "b1", provider, &one, 1)
	for _, text := range []string{"b2", "b3"} {
		if _, err := b.sendPrompt(context.Background(), text, "u1", nil); err != nil {
			t.Fatal(err)
		}
	}
	// b waits for the slot with no harness (IMM-2438).
	sa := rig.launcher.all()[0]
	if n := len(rig.launcher.all()); n != 1 {
		t.Fatalf("%d harnesses launched while b waits for the slot, want a's only", n)
	}

	m, err := b.processNext(3)
	if err != nil || m.N != 3 || !m.Queued {
		t.Fatalf("process next 3 = %+v, %v; want message 3, still queued", m, err)
	}
	if _, err := b.processNext(3); err != nil {
		t.Fatalf("repeat process next 3: %v", err)
	}
	if _, err := b.processNext(2); err != nil {
		t.Fatalf("process next 2: %v", err)
	}
	waitUntil(t, "both moves stored", func() bool {
		rig.store.mu.Lock()
		defer rig.store.mu.Unlock()
		return len(rig.store.priorities) >= 2
	})
	rig.store.mu.Lock()
	got := append([]sqlc.SetSessionMessagePriorityParams(nil), rig.store.priorities...)
	rig.store.mu.Unlock()
	if len(got) != 2 || got[0].N != 3 || got[0].Priority != 1 || got[1].N != 2 || got[1].Priority != 2 {
		t.Fatalf("priority writes = %+v, want exactly message 3 at 1 then message 2 at 2 (the repeat writes nothing)", got)
	}
	for _, w := range got {
		if w.Generation != 1 || w.SessionID != b.id {
			t.Errorf("priority write %+v, want session %v at generation 1", w, b.id)
		}
	}

	h.complete(sa)
	waitUntil(t, "b launches and sends its queue", func() bool {
		all := rig.launcher.all()
		return len(all) == 2 && len(sentIDs(all[1])) == 3
	})
	sb := rig.launcher.all()[1]
	want := []string{promptID(b, 2), promptID(b, 3), promptID(b, 1)}
	if ids := sentIDs(sb); strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Errorf("b sent %v, want %v", ids, want)
	}
	_ = a
}

// TestProcessNextMovesTheSlotWaitUp: of two sessions waiting for a
// provider's only slot, the one whose message was moved is granted first,
// whichever asked first. Moving the message already first in its own
// session still moves the wait: the line is the provider's.
func TestProcessNextMovesTheSlotWaitUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		promote string // "", "b" or "c"
		first   string // which waiter runs first
	}{
		{"first come first served", "", "b"},
		{"the later waiter is moved up", "c", "c"},
		{"the earlier waiter moved is unchanged", "b", "b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			one := int32(1)
			rig := newConvRig(t, &sessionPlan{})
			h := newSerialHarness(func(string) bool { return true })
			h.install(rig.launcher)
			provider, err := newUUID()
			if err != nil {
				t.Fatal(err)
			}
			key := uuidString(provider)
			rig.startOn(t, "a", provider, &one)
			rig.waitTurnStarted(t)
			b := waitingOn(t, rig, "b", provider, &one, 1)
			c := waitingOn(t, rig, "c", provider, &one, 2)
			// Only a holds a pod: b and c launch one when their turn comes
			// (IMM-2438).
			sa := rig.launcher.all()[0]
			if n := len(rig.launcher.all()); n != 1 {
				t.Fatalf("%d harnesses launched while two sessions wait, want only a's", n)
			}
			if tc.promote != "" {
				r := map[string]*sessionRun{"b": b, "c": c}[tc.promote]
				if _, err := r.processNext(1); err != nil {
					t.Fatal(err)
				}
			}
			if running, waiting := rig.runner.slots.counts(key); running != 1 || waiting != 2 {
				t.Fatalf("slots after the move: %d running, %d waiting; want 1 and 2", running, waiting)
			}

			h.complete(sa)
			winner := map[string]*sessionRun{"b": b, "c": c}[tc.first]
			waitUntil(t, "the first waiter launches and runs", func() bool {
				all := rig.launcher.all()
				return len(all) == 2 && len(sentIDs(all[1])) == 1
			})
			if got := rig.launcher.all()[1].spec.SessionID; got != winner.idStr {
				t.Errorf("the harness launched next is session %s, want %s's", got, tc.first)
			}
			if n := len(rig.launcher.all()); n != 2 {
				t.Errorf("%d harnesses launched, want the other waiter's to wait for the first to finish", n)
			}
			if running, waiting := rig.runner.slots.counts(key); running != 1 || waiting != 1 {
				t.Errorf("slots with the first waiter running: %d running, %d waiting; want 1 and 1", running, waiting)
			}
		})
	}
}

// TestProcessNextRefusals: each message a run cannot move says why.
func TestProcessNextRefusals(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	r := rig.start(t, "one")
	rig.waitTurnStarted(t)
	waitUntil(t, "message 1 taken in", func() bool { return len(rig.store.consumedNs()) == 1 })
	// Sent to the harness, which holds it behind the open turn.
	if _, err := r.sendPrompt(context.Background(), "two", "u1", nil); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		n    int
		want error
	}{
		{"taken in", 1, errMessageNotQueued},
		{"held by the harness", 2, errMessageSent},
		{"unknown", 99, errNoSuchMessage},
	} {
		if m, err := r.processNext(tc.n); !errors.Is(err, tc.want) {
			t.Errorf("%s: process next %d = %+v, %v; want %v", tc.name, tc.n, m, err, tc.want)
		}
	}
	rig.store.mu.Lock()
	writes := len(rig.store.priorities)
	rig.store.mu.Unlock()
	if writes != 0 {
		t.Errorf("a refused move wrote %d priorities", writes)
	}

	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
	if _, err := r.processNext(2); !errors.Is(err, errSessionEnded) {
		t.Errorf("process next after the stop = %v, want %v", err, errSessionEnded)
	}
}

// TestProcessNextOnAResumedRunKeepsStoredPriority: a launch's queued
// messages come back from the store with the priority they were given, and
// are sent in that order; a message the previous launch finished is "not
// queued", not unknown.
func TestProcessNextOnAResumedRunKeepsStoredPriority(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "two")
	queueThird(rig, id, cid)

	if rec := rig.processNext(t, rig.project, cid, 3); rec.Code != http.StatusOK {
		t.Fatalf("process next = %d: %s", rec.Code, rec.Body)
	}
	if got := rig.priorityOf(id, 3); got != 1 {
		t.Fatalf("stored priority of message 3 = %d, want 1", got)
	}
	if got := rig.priorityOf(id, 2); got != 0 {
		t.Fatalf("stored priority of message 2 = %d, want 0", got)
	}
	// A repeat changes nothing.
	if rec := rig.processNext(t, rig.project, cid, 3); rec.Code != http.StatusOK {
		t.Fatalf("repeat = %d: %s", rec.Code, rec.Body)
	}
	if got := rig.priorityOf(id, 3); got != 1 {
		t.Errorf("stored priority of message 3 after a repeat = %d, want 1", got)
	}

	launches := len(rig.launcher.all())
	if got := rig.api.resumeQueued(cid); got != resumeSettled {
		t.Fatalf("resume = %v, want settled", got)
	}
	waitUntil(t, "the resumed harness gets both messages", func() bool {
		all := rig.launcher.all()
		return len(all) > launches && len(all[launches].promptList()) == 2
	})
	got := sentIDs(rig.launcher.all()[launches])
	if want := []string{"conv-" + cid + "-3", "conv-" + cid + "-2"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("resumed prompts = %v, want %v", got, want)
	}

	// On the resumed run, message 1 (finished before) is not queued, and
	// the sent ones cannot move.
	r := rig.api.runner.activeSession(cid)
	if r == nil {
		t.Fatal("the resumed run is not in flight")
	}
	if _, err := r.processNext(1); !errors.Is(err, errMessageNotQueued) {
		t.Errorf("process next on a message of an earlier launch = %v, want %v", err, errMessageNotQueued)
	}
}

func queueThird(rig *convAPIRig, id pgtype.UUID, cid string) {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	rig.db.messages[id] = append(rig.db.messages[id], sqlc.SessionMessage{
		SessionID: id, N: 3, PromptID: "conv-" + cid + "-3", Prompt: "three", CreatedBy: "u2",
		SentAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, Queued: true,
	})
}

func (rig *convAPIRig) processNext(t *testing.T, project, cid string, n int) *httptest.ResponseRecorder {
	t.Helper()
	path := convPath(ConversationMessageProcessNextPath, project, cid)
	return rig.do(t, http.MethodPost, strings.Replace(path, "{n}", strconv.Itoa(n), 1), "")
}

func (rig *convAPIRig) priorityOf(id pgtype.UUID, n int32) int64 {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	for _, m := range rig.db.messages[id] {
		if m.N == n {
			return m.Priority
		}
	}
	return -1
}

// TestProcessNextRoute: the HTTP answers for a session nobody runs
// here, in the project it is asked in.
func TestProcessNextRoute(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "two")
	queueThird(rig, id, cid)

	var body struct {
		Message ConversationMessage `json:"message"`
	}
	rec := rig.processNext(t, rig.project, cid, 3)
	if rec.Code != http.StatusOK {
		t.Fatalf("process next = %d: %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Message.N != 3 || !body.Message.Queued || body.Message.CreatedBy != "u2" {
		t.Errorf("body = %s (%v), want message 3, queued, from u2", rec.Body, err)
	}

	// The caller holds Requests: Patch in both projects, so the other one
	// answers 404 for the session, not 403 for the permission.
	both := grantsIn(rig.project, convRead, msgCreate, msgRead, reqPatch)
	for k := range grantsIn(rig.other, reqPatch) {
		both[k] = true
	}
	rig.authz.set(both)
	for _, tc := range []struct {
		name    string
		project string
		n       int
		want    int
	}{
		{"unknown message", rig.project, 99, http.StatusNotFound},
		{"message of another project's conversation", rig.other, 3, http.StatusNotFound},
		{"finished message", rig.project, 1, http.StatusConflict},
	} {
		rec := rig.processNext(t, tc.project, cid, tc.n)
		if rec.Code != tc.want {
			t.Errorf("%s = %d, want %d: %s", tc.name, rec.Code, tc.want, rec.Body)
		}
		if tc.n == 1 && !strings.Contains(rec.Body.String(), "not queued") {
			t.Errorf("%s said %s, want it to say the message is not queued", tc.name, rec.Body)
		}
	}

	for status, want := range map[string]int{
		SessionStopped: http.StatusConflict,
		SessionFailed:  http.StatusConflict,
		// Running with no run here: another server owns its queue.
		SessionRunning: http.StatusConflict,
	} {
		rig.db.mu.Lock()
		row := rig.db.convs[id]
		row.Status = status
		rig.db.convs[id] = row
		rig.db.mu.Unlock()
		rec := rig.processNext(t, rig.project, cid, 2)
		if rec.Code != want {
			t.Errorf("a %s session = %d, want %d: %s", status, rec.Code, want, rec.Body)
		}
		if status == SessionRunning && !strings.Contains(rec.Body.String(), "another server") {
			t.Errorf("running elsewhere said %s, want it to name the other server", rec.Body)
		}
		if got := rig.priorityOf(id, 2); got != 0 {
			t.Errorf("a refused move on a %s session stored priority %d", status, got)
		}
	}

	// Without Requests: Patch the route refuses.
	rig.authz.set(grantsIn(rig.project, convRead, msgCreate, msgRead))
	if rec := rig.processNext(t, rig.project, cid, 2); rec.Code != http.StatusForbidden {
		t.Errorf("without Requests: Patch = %d, want 403: %s", rec.Code, rec.Body)
	}
}

// TestRequestPatchable: a caller marked own-only reaches only the requests
// it sent; the mark is what IMM-2024's own variant sets.
func TestRequestPatchable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if !requestPatchable(ctx, "someone") {
		t.Error("a caller who holds Requests: Patch was refused somebody's request")
	}
	own := noteOwnOnly(ctx)
	if requestPatchable(own, "someone") {
		t.Error("an own-only caller with no identity reached a request")
	}
	own = noteRequestToken(own, &Token{Name: "me"})
	if !requestPatchable(own, (&Token{Name: "me"}).Actor()) {
		t.Error("an own-only caller was refused its own request")
	}
	if requestPatchable(own, "token:other") {
		t.Error("an own-only caller reached another sender's request")
	}
}

// TestProviderSlotPromote: only a slot that waits is moved, to the front,
// and the others keep their order.
func TestProviderSlotPromote(t *testing.T) {
	t.Parallel()
	s := newProviderSlots()
	holder := s.join("k", 1, true, time.Time{})
	second, third, fourth := s.join("k", 1, true, time.Time{}), s.join("k", 1, true, time.Time{}), s.join("k", 1, true, time.Time{})
	order := func() []*providerSlot {
		s.mu.Lock()
		defer s.mu.Unlock()
		return append([]*providerSlot(nil), s.lines["k"].waiting...)
	}
	same := func(got, want []*providerSlot) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range got {
			if got[i] != want[i] {
				return false
			}
		}
		return true
	}
	if !fourth.promote() || !same(order(), []*providerSlot{fourth, second, third}) {
		t.Fatalf("promoting the last waiter left the line %v", order())
	}
	if !fourth.promote() || !same(order(), []*providerSlot{fourth, second, third}) {
		t.Errorf("promoting the first waiter changed the line to %v", order())
	}
	if !third.promote() || !same(order(), []*providerSlot{third, fourth, second}) {
		t.Errorf("promoting the last waiter again left the line %v", order())
	}
	if holder.promote() || !same(order(), []*providerSlot{third, fourth, second}) {
		t.Errorf("a granted slot was promoted, or moved the line to %v", order())
	}
	second.release()
	if second.promote() || !same(order(), []*providerSlot{third, fourth}) {
		t.Errorf("a slot that left the line was promoted, or the line became %v", order())
	}
	var none *providerSlot
	if none.promote() {
		t.Error("a nil slot was promoted")
	}
	holder.release()
	if !third.granted {
		t.Error("after the holder released, the promoted waiter was not granted first")
	}
}

// TestProcessNextOwnOnly: a caller marked own-only reaches only the requests
// it sent, on a run in flight here and in the store alike, and another's
// answers 404 as an unknown one does.
func TestProcessNextOwnOnly(t *testing.T) {
	t.Parallel()
	me := &Token{Name: "me"}
	ctx := noteRequestToken(noteOwnOnly(context.Background()), me)

	t.Run("run in flight", func(t *testing.T) {
		rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
		c := rig.create(t, "first")
		waitUntil(t, "the first message sent", func() bool {
			all := rig.launcher.all()
			return len(all) == 1 && len(all[0].promptList()) == 1
		})
		if rec := rig.send(t, c.ID, "second"); rec.Code != http.StatusAccepted {
			t.Fatalf("send = %d: %s", rec.Code, rec.Body)
		}
		r := rig.api.runner.activeSession(c.ID)
		if r == nil {
			t.Fatal("the session is not in flight")
		}
		row, err := rig.api.projectSession(ctx, rig.project, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		// Sent mid-turn: the harness holds it, so its sender is told so (409),
		// and anyone else is told there is no such message (404).
		_, err = rig.api.processNext(ctx, row, 2, func(r *sessionRun) (ConversationMessage, error) { return r.processNext(2) })
		if code := errStatus(err); code != http.StatusNotFound {
			t.Errorf("another sender's message = %v, want 404", err)
		}
		r.mu.Lock()
		for i := range r.prompts {
			r.prompts[i].author = me.Actor()
		}
		r.mu.Unlock()
		_, err = rig.api.processNext(ctx, row, 2, func(r *sessionRun) (ConversationMessage, error) { return r.processNext(2) })
		if code := errStatus(err); code != http.StatusConflict {
			t.Errorf("own message = %v, want 409 (held by the harness)", err)
		}
	})

	t.Run("stored", func(t *testing.T) {
		rig := newConvAPIRig(t, nil)
		cid, id := rig.queueOn(t, "two")
		queueThird(rig, id, cid)
		rig.db.mu.Lock()
		ms := rig.db.messages[id]
		ms[2].CreatedBy = me.Actor()
		rig.db.mu.Unlock()
		row, err := rig.api.projectSession(ctx, rig.project, cid)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rig.api.processNext(ctx, row, 2, func(r *sessionRun) (ConversationMessage, error) { return r.processNext(2) }); errStatus(err) != http.StatusNotFound {
			t.Errorf("another sender's message = %v, want 404", err)
		}
		if got := rig.priorityOf(id, 2); got != 0 {
			t.Errorf("a refused move stored priority %d", got)
		}
		if _, err := rig.api.processNext(ctx, row, 3, nil); err != nil {
			t.Errorf("own message: %v", err)
		}
		if got := rig.priorityOf(id, 3); got != 1 {
			t.Errorf("own message priority = %d, want 1", got)
		}
	})
}

// errStatus is the HTTP status of a huma error, 0 for none or another kind.
func errStatus(err error) int {
	var se huma.StatusError
	if errors.As(err, &se) {
		return se.GetStatus()
	}
	return 0
}
