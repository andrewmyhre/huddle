package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// These tests cover the queued status (IMM-2413): a session whose next
// turn waits for a slot of its provider is stored and reported queued, and
// running again once it has the slot.

// queuedRig is a rig with a provider limited to one turn and its only slot
// held by the test, so a session started on it has to wait.
type queuedRig struct {
	*convRig
	provider pgtype.UUID
	limit    *int32
}

func newQueuedRig(t *testing.T, plan *sessionPlan) *queuedRig {
	t.Helper()
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	one := int32(1)
	return &queuedRig{convRig: newConvRig(t, plan), provider: provider, limit: &one}
}

// hold takes the provider's only slot.
func (q *queuedRig) hold(t *testing.T) *providerSlot {
	t.Helper()
	h := q.runner.slots.acquire(context.Background(), q.provider, q.limit)
	select {
	case <-h.ready:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the provider's slot was not free to hold")
	}
	t.Cleanup(h.release)
	return h
}

func (q *queuedRig) start(t *testing.T, first string) *sessionRun {
	t.Helper()
	return q.startOn(t, first, q.provider, q.limit)
}

func (q *queuedRig) waitStatuses(t *testing.T, want ...string) {
	t.Helper()
	waitUntil(t, "statuses "+strings.Join(want, ","), func() bool {
		return strings.Join(q.store.statusList(), ",") == strings.Join(want, ",")
	})
}

// TestSessionWaitsQueuedThenRuns: a turn that has to wait is stored
// queued and reads queued live; once the slot is granted it is running
// again, and the turn's end is idle, in that order.
func TestSessionWaitsQueuedThenRuns(t *testing.T) {
	t.Parallel()
	q := newQueuedRig(t, &sessionPlan{})
	h := q.hold(t)
	r := q.start(t, "a")
	q.waitStatuses(t, SessionRunning, SessionQueued)
	if status, _ := r.live(); status != SessionQueued {
		t.Errorf("live status while waiting = %s, want queued", status)
	}
	h.release()
	q.waitStatuses(t, SessionRunning, SessionQueued, SessionRunning, SessionIdle)
	if status, _ := r.live(); status != SessionIdle {
		t.Errorf("live status after the turn = %s, want idle", status)
	}
}

// TestSessionImmediateGrantStoresNoQueued: a free slot is granted at
// once, so the run stores no queued and no second running.
func TestSessionImmediateGrantStoresNoQueued(t *testing.T) {
	t.Parallel()
	for name, limit := range map[string]*int32{"no limit": nil, "limit with room": func() *int32 { v := int32(2); return &v }()} {
		t.Run(name, func(t *testing.T) {
			q := newQueuedRig(t, &sessionPlan{})
			q.limit = limit
			q.start(t, "a")
			q.waitStatuses(t, SessionRunning, SessionIdle)
			time.Sleep(50 * time.Millisecond)
			q.assertStatuses(t, SessionRunning, SessionIdle)
		})
	}
}

// TestSessionQueuesAgainForALaterTurn: a follow-up whose turn waits
// again goes back to queued, and to running when it is granted.
func TestSessionQueuesAgainForALaterTurn(t *testing.T) {
	t.Parallel()
	q := newQueuedRig(t, &sessionPlan{})
	r := q.start(t, "a")
	q.waitStatuses(t, SessionRunning, SessionIdle)
	h := q.hold(t)
	if _, err := r.sendPrompt(context.Background(), "two", "u1", nil); err != nil {
		t.Fatal(err)
	}
	q.waitStatuses(t, SessionRunning, SessionIdle, SessionRunning, SessionQueued)
	if status, _ := r.live(); status != SessionQueued {
		t.Errorf("live status while the follow-up waits = %s, want queued", status)
	}
	h.release()
	q.waitStatuses(t, SessionRunning, SessionIdle, SessionRunning, SessionQueued, SessionRunning, SessionIdle)
}

// TestSessionStoppedWhileQueuedEndsStopped: the final status is the
// last write, and nothing queued or running follows it, even when the slot
// is granted afterwards.
func TestSessionStoppedWhileQueuedEndsStopped(t *testing.T) {
	t.Parallel()
	q := newQueuedRig(t, &sessionPlan{})
	h := q.hold(t)
	r := q.start(t, "a")
	q.waitStatuses(t, SessionRunning, SessionQueued)
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
	h.release()
	time.Sleep(50 * time.Millisecond)
	q.assertStatuses(t, SessionRunning, SessionQueued, SessionStopped)
}

// TestSessionQueuedWritesStopOnceEnding: slotWaiting and slotGranted
// store nothing once the run is ending, because the final status follows,
// and slotWaiting stores a wait only once.
func TestSessionQueuedWritesStopOnceEnding(t *testing.T) {
	t.Parallel()
	q := newQueuedRig(t, &sessionPlan{})
	r := q.start(t, "a")
	q.waitStatuses(t, SessionRunning, SessionIdle)
	// The idle run is between turns with nothing to wait for. Waiting twice
	// stores one queued; a grant stores running.
	r.slotWaiting()
	r.slotWaiting()
	r.flush()
	q.assertStatuses(t, SessionRunning, SessionIdle, SessionQueued)
	r.slotGranted()
	r.slotGranted()
	r.flush()
	q.assertStatuses(t, SessionRunning, SessionIdle, SessionQueued, SessionRunning)

	r.mu.Lock()
	r.closing = true
	r.mu.Unlock()
	r.slotWaiting()
	r.flush()
	r.mu.Lock()
	waiting := r.waitingSlot
	r.waitingSlot = true
	r.mu.Unlock()
	if waiting {
		t.Error("slotWaiting marked a wait on an ending run")
	}
	r.slotGranted()
	r.flush()
	q.assertStatuses(t, SessionRunning, SessionIdle, SessionQueued, SessionRunning)
	r.mu.Lock()
	r.closing = false
	r.mu.Unlock()
}

// TestSessionQueuedWriteOfASupersededRunIsFenced: a run another launch
// has superseded stores neither queued nor the running that follows its
// grant; the refused write supersedes the run.
func TestSessionQueuedWriteOfASupersededRunIsFenced(t *testing.T) {
	t.Parallel()
	t.Run("queued", func(t *testing.T) {
		q := newQueuedRig(t, &sessionPlan{})
		h := q.hold(t)
		q.store.claim() // a newer launch owns the session before the run waits
		r := q.start(t, "a")
		waitUntil(t, "the run is superseded", r.isSuperseded)
		h.release()
		q.assertStatuses(t)
	})
	t.Run("running after the grant", func(t *testing.T) {
		q := newQueuedRig(t, &sessionPlan{})
		h := q.hold(t)
		r := q.start(t, "a")
		q.waitStatuses(t, SessionRunning, SessionQueued)
		q.store.claim()
		h.release()
		waitUntil(t, "the run is superseded", r.isSuperseded)
		q.assertStatuses(t, SessionRunning, SessionQueued)
	})
}

// TestSessionInFlightStatus: queued is held by a run like running, and
// neither is resumable.
func TestSessionInFlightStatus(t *testing.T) {
	t.Parallel()
	for status, want := range map[string]bool{
		SessionRunning: true, SessionQueued: true, SessionIdle: false,
		SessionInterrupted: false, SessionFailed: false, SessionStopped: false,
	} {
		if got := sessionInFlightStatus(status); got != want {
			t.Errorf("sessionInFlightStatus(%q) = %v, want %v", status, got, want)
		}
	}
	if sessionResumable(SessionQueued) {
		t.Error("a queued session is resumable")
	}
}

// TestSessionGrantNoticedByThePumpStillLeavesQueued: a follow-up arrives
// while the run waits, and the slot is granted (by acceptHook, between the
// accept and the pump) before the slot channel is read. The pump then takes
// the grant itself and clears the channel, yet the wait must still end in
// running, and the next wait must store queued again.
func TestSessionGrantNoticedByThePumpStillLeavesQueued(t *testing.T) {
	t.Parallel()
	q := newQueuedRig(t, &sessionPlan{})
	h := q.hold(t)
	r := q.start(t, "a")
	q.waitStatuses(t, SessionRunning, SessionQueued)
	q.runner.acceptHook = h.release
	if _, err := r.sendPrompt(context.Background(), "two", "u1", nil); err != nil {
		t.Fatal(err)
	}
	q.runner.acceptHook = nil
	q.waitStatuses(t, SessionRunning, SessionQueued, SessionRunning, SessionIdle)
	if r.slotWaitingNow() {
		t.Fatal("the run still thinks it waits after the grant")
	}
	// A second wait stores queued again, and its grant running.
	h2 := q.hold(t)
	if _, err := r.sendPrompt(context.Background(), "three", "u1", nil); err != nil {
		t.Fatal(err)
	}
	q.waitStatuses(t, SessionRunning, SessionQueued, SessionRunning, SessionIdle, SessionRunning, SessionQueued)
	h2.release()
	q.waitStatuses(t, SessionRunning, SessionQueued, SessionRunning, SessionIdle, SessionRunning, SessionQueued, SessionRunning, SessionIdle)
}

// TestSessionAcceptWhileQueuedStaysQueued: a message accepted while the
// run waits for its provider's slot does not store running (IMM-2445); the
// session stays queued until the slot is granted.
func TestSessionAcceptWhileQueuedStaysQueued(t *testing.T) {
	t.Parallel()
	q := newQueuedRig(t, &sessionPlan{})
	h := q.hold(t)
	r := q.start(t, "a")
	q.waitStatuses(t, SessionRunning, SessionQueued)
	// Between turns, as the run is before its first turn takes the slot.
	r.mu.Lock()
	r.inFlight = false
	r.mu.Unlock()
	r.accept("two", "u1", nil, nil, false, keyedSend{})
	r.flush()
	q.assertStatuses(t, SessionRunning, SessionQueued)
	h.release()
	q.waitStatuses(t, SessionRunning, SessionQueued, SessionRunning, SessionIdle)
}
