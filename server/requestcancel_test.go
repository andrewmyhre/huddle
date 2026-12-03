package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// These tests cover cancelling one queued message (IMM-2786): the run's own
// call, the HTTP endpoint on a live run and on a stored session, and the
// can_cancel flag.

func (rig *convAPIRig) cancelRec(t *testing.T, project, cid string, n int) (int, string) {
	t.Helper()
	path := convPath(ConversationMessageCancelPath, project, cid)
	rec := rig.do(t, http.MethodPost, strings.Replace(path, "{n}", strconv.Itoa(n), 1), "")
	return rec.Code, rec.Body.String()
}

func (s *sendNowRig) storedCancelled(n int32) bool {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	for _, c := range s.store.complete {
		if c.N == n && c.Failure == "cancelled" && c.Success.Valid && !c.Success.Bool && c.Error == cancelledQueuedError {
			return true
		}
	}
	return false
}

// kickHook makes the runner report each handled cancel kick by session id.
func kickHook(rig *convRig) chan string {
	kicks := make(chan string, 8)
	h := func(r *sessionRun) { kicks <- r.idStr }
	rig.runner.cancelKickHook.Store(&h)
	return kicks
}

// awaitKick blocks until the drive loop of session id has handled a cancel
// kick: no polling, no sleep.
func awaitKick(t *testing.T, kicks chan string, id string) {
	t.Helper()
	for {
		select {
		case got := <-kicks:
			if got == id {
				return
			}
		case <-time.After(loadFactor * 10 * time.Second):
			t.Fatal("the drive loop never handled the cancel")
		}
	}
}

// settledIdle reports whether r has nothing in flight and no wait for a slot:
// the state settleCancelled leaves it in (its idle status write follows
// through the ordered writes, which a test cannot observe without a poll).
func settledIdle(r *sessionRun) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.inFlight && !r.waitingSlot
}

// turnOpenOn waits until r's first message has an open turn on the harness.
func turnOpenOn(t *testing.T, r *sessionRun) {
	t.Helper()
	waitUntil(t, "the turn is open", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.prompts) > 0 && r.prompts[0].turnID != "" && !r.prompts[0].done
	})
}

// A message the server holds is cancelled: it is stored as failed
// "cancelled", is never sent, the next one goes when the turn ends, and a
// repeat and every message that is not cancellable say why.
func TestCancelQueuedOnARun(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, false, "one")
	two := s.send(t, "held two", attachment())
	three := s.send(t, "held three", attachment())

	m, err := s.run.cancelQueued(two)
	if err != nil {
		t.Fatal(err)
	}
	if m.N != two || m.Queued || m.Failure != "cancelled" || m.Success == nil || *m.Success || m.CompletedAt == nil {
		t.Errorf("cancelled message = %+v, want settled as failed with failure cancelled", m)
	}
	waitUntil(t, "the cancellation is stored", func() bool { return s.storedCancelled(int32(two)) })
	for _, tc := range []struct {
		name string
		n    int
		want error
	}{
		{"a repeat", two, errMessageNotQueued},
		{"the running message", 1, errMessageNotQueued},
		{"unknown", 99, errNoSuchMessage},
	} {
		if _, err := s.run.cancelQueued(tc.n); !errors.Is(err, tc.want) {
			t.Errorf("%s: cancel %d = %v, want %v", tc.name, tc.n, err, tc.want)
		}
	}
	// The cancelled message is no longer a request, and the other keeps its place.
	if live := liveRequestOf(s.run, two, nil); !live.done {
		t.Error("the cancelled message still reads as open")
	}
	s.h.complete(s.sess)
	waitUntil(t, "message 3 is sent", func() bool { return strings.Contains(s.sent(), s.ids(three)) })
	if strings.Contains(s.sent(), s.ids(two)) {
		t.Errorf("sent = %s: the cancelled message went to the harness", s.sent())
	}
}

// A message the harness already holds cannot be taken back.
func TestCancelQueuedRefusesAMessageTheHarnessHolds(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, false, "one")
	two := s.send(t, "held by the harness")
	waitUntil(t, "message 2 is sent", func() bool { return strings.Contains(s.sent(), s.ids(two)) })
	if _, err := s.run.cancelQueued(two); !errors.Is(err, errMessageSent) {
		t.Errorf("cancel = %v, want %v", err, errMessageSent)
	}
	s.store.mu.Lock()
	n := len(s.store.complete)
	s.store.mu.Unlock()
	if n != 0 {
		t.Errorf("a refused cancel stored %d completions", n)
	}
}

// With the only unsent message cancelled, the session goes idle when its
// turn ends, and the cancelled message is never sent.
func TestCancelQueuedLeavesTheSessionIdle(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, false, "one")
	two := s.send(t, "held two", attachment())
	if _, err := s.run.cancelQueued(two); err != nil {
		t.Fatal(err)
	}
	s.h.complete(s.sess)
	waitUntil(t, "the session is idle", func() bool {
		st := s.store.statusList()
		return len(st) > 0 && st[len(st)-1] == SessionIdle
	})
	if got := s.sent(); got != s.ids(1) {
		t.Errorf("sent = %s, want only message 1", got)
	}
}

// A session that waits for its provider's slot to launch, with one message,
// which is cancelled: once its harness is up the drive loop handles the
// cancel, the session is idle with nothing in flight, the slot is back with
// the provider, and nothing was sent.
func TestCancelQueuedWhileWaitingForASlot(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	kicks := kickHook(rig)
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.startOn(t, "a", provider, &one)
	rig.waitTurnStarted(t)
	b := waitingOn(t, rig, "b", provider, &one, 1)
	sa := rig.launcher.all()[0]
	if _, err := b.cancelQueued(1); err != nil {
		t.Fatal(err)
	}
	h.complete(sa)
	awaitKick(t, kicks, b.idStr)
	if !settledIdle(b) {
		t.Error("after the cancel b still has a message in flight or a wait for a slot, want it settled idle")
	}
	if running, waiting := rig.runner.slots.counts(uuidString(provider)); running != 0 || waiting != 0 {
		t.Errorf("slots = %d running, %d waiting; want none", running, waiting)
	}
	if n := len(rig.launcher.all()); n != 2 {
		t.Fatalf("%d harnesses launched, want 2", n)
	}
	if got := sentIDs(rig.launcher.all()[1]); len(got) != 0 {
		t.Errorf("b's harness was sent %v, want nothing", got)
	}
}

// The endpoint on a live run, and the flag: it follows can_process_next's
// grant walk but stays true for the request already next.
func TestCancelQueuedRouteAndFlag(t *testing.T) {
	t.Parallel()
	rig, c, run, _, _ := openTurnRig(t, false)
	two, err := run.sendMessage(context.Background(), "held", testSub, nil, nil, false, attachment())
	if err != nil {
		t.Fatal(err)
	}
	rig.waitListed(t, c.ID, two.N)
	it, _ := rig.requestItem(t, c.ID, two.N, requestScope{all: true})
	if !it.CanCancel || it.CanProcessNext {
		t.Fatalf("flags = cancel %v, process next %v, want true and false (it is already next)", it.CanCancel, it.CanProcessNext)
	}
	if it, _ := rig.requestItem(t, c.ID, 1, requestScope{all: true}); it.CanCancel {
		t.Error("can_cancel on the running request")
	}
	if code, body := rig.cancelRec(t, rig.project, c.ID, 99); code != http.StatusNotFound {
		t.Errorf("unknown message = %d: %s, want 404", code, body)
	}
	if code, body := rig.cancelRec(t, rig.project, c.ID, 1); code != http.StatusConflict || !strings.Contains(body, "not queued") {
		t.Errorf("running message = %d: %s, want 409 not queued", code, body)
	}
	if code, _ := rig.cancelRec(t, rig.other, c.ID, two.N); code != http.StatusForbidden {
		t.Errorf("a project the caller has no grant in = %d, want 403", code)
	}
	code, body := rig.cancelRec(t, rig.project, c.ID, two.N)
	if code != http.StatusOK || !strings.Contains(body, `"failure":"cancelled"`) {
		t.Fatalf("cancel = %d: %s, want 200 with failure cancelled", code, body)
	}
	if code, _ := rig.cancelRec(t, rig.project, c.ID, two.N); code != http.StatusConflict {
		t.Errorf("repeat = %d, want 409", code)
	}
	if it, found := rig.requestItem(t, c.ID, two.N, requestScope{all: true}); found && it.CanCancel {
		t.Error("can_cancel after the cancel")
	}
}

// A message the harness holds, a single-reply conversation and a cut in
// progress each hide the flag and refuse the call.
func TestCancelQueuedFlagFalseWhereTheCallRefuses(t *testing.T) {
	t.Parallel()
	t.Run("held by the harness", func(t *testing.T) {
		rig, c, run, _, _ := openTurnRig(t, false)
		two, _ := run.sendMessage(context.Background(), "held", testSub, nil, nil, false)
		rig.waitListed(t, c.ID, two.N)
		if it, _ := rig.requestItem(t, c.ID, two.N, requestScope{all: true}); it.CanCancel {
			t.Error("can_cancel on a message the harness holds")
		}
		if code, body := rig.cancelRec(t, rig.project, c.ID, two.N); code != http.StatusConflict || !strings.Contains(body, "already with the agent") {
			t.Errorf("cancel = %d: %s, want 409 already with the agent", code, body)
		}
	})
	t.Run("single reply", func(t *testing.T) {
		rig, c, run, _, _ := openTurnRig(t, false)
		two, _ := run.sendMessage(context.Background(), "held", testSub, nil, nil, false, attachment())
		rig.waitListed(t, c.ID, two.N)
		run.mu.Lock()
		run.singleReply = true
		run.mu.Unlock()
		if it, _ := rig.requestItem(t, c.ID, two.N, requestScope{all: true}); it.CanCancel {
			t.Error("can_cancel on a single-reply conversation")
		}
		if code, body := rig.cancelRec(t, rig.project, c.ID, two.N); code != http.StatusConflict || !strings.Contains(body, "single-reply") {
			t.Errorf("cancel = %d: %s, want 409 single-reply", code, body)
		}
	})
	t.Run("a send now is cutting the turn", func(t *testing.T) {
		rig, c, run, h, _ := openTurnRig(t, true)
		h.mu.Lock()
		h.ignoreInterrupt = true
		h.mu.Unlock()
		two, _ := run.sendMessage(context.Background(), "urgent", testSub, nil, nil, false, attachment())
		three, _ := run.sendMessage(context.Background(), "other", testSub, nil, nil, false, attachment())
		rig.waitListed(t, c.ID, three.N)
		if code, body := rig.sendNowRec(t, rig.project, c.ID, two.N); code != http.StatusOK {
			t.Fatalf("send now = %d: %s", code, body)
		}
		if it, _ := rig.requestItem(t, c.ID, three.N, requestScope{all: true}); it.CanCancel {
			t.Error("can_cancel during the interrupt")
		}
		if code, _ := rig.cancelRec(t, rig.project, c.ID, three.N); code != http.StatusConflict {
			t.Errorf("cancel during the interrupt = %d, want 409", code)
		}
	})
}

// A caller whose grant is only Requests: PatchOwn cancels its own request and
// gets 404 and no flag on another sender's.
func TestCancelQueuedWithOnlyPatchOwn(t *testing.T) {
	t.Parallel()
	rig, c, run, _, _ := openTurnRig(t, false)
	mine, _ := run.sendMessage(context.Background(), "mine", testSub, nil, nil, false, attachment())
	theirs, _ := run.sendMessage(context.Background(), "theirs", "someone-else", nil, nil, false, attachment())
	rig.waitListed(t, c.ID, theirs.N)
	var project pgtype.UUID
	if err := project.Scan(rig.project); err != nil {
		t.Fatal(err)
	}
	own := requestScope{ownProjects: []pgtype.UUID{project}}
	rig.authz.set(map[string]bool{rig.project + "|Requests|PatchOwn": true})
	if it, _ := rig.requestItem(t, c.ID, theirs.N, own); it.CanCancel {
		t.Error("can_cancel on another sender's request")
	}
	if code, _ := rig.cancelRec(t, rig.project, c.ID, theirs.N); code != http.StatusNotFound {
		t.Errorf("another sender's request = %d, want 404", code)
	}
	if it, _ := rig.requestItem(t, c.ID, mine.N, own); !it.CanCancel {
		t.Error("can_cancel on its own request = false")
	}
	if code, body := rig.cancelRec(t, rig.project, c.ID, mine.N); code != http.StatusOK {
		t.Errorf("own request = %d: %s, want 200", code, body)
	}
	rig.authz.set(map[string]bool{})
	if code, _ := rig.cancelRec(t, rig.project, c.ID, mine.N); code != http.StatusForbidden {
		t.Errorf("no grant = %d, want 403", code)
	}
}

// A session no run holds (idle, waiting to resume): the row is settled in the
// store, a repeat is 409, and a session that ended refuses.
func TestCancelQueuedOnAStoredSession(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "two")
	queueThird(rig, id, cid)
	if it, found := rig.requestItem(t, cid, 2, requestScope{all: true}); !found || !it.CanCancel {
		t.Errorf("flag on a stored queued message = %+v (listed %v), want can_cancel", it, found)
	}
	code, body := rig.cancelRec(t, rig.project, cid, 2)
	if code != http.StatusOK || !strings.Contains(body, `"failure":"cancelled"`) {
		t.Fatalf("cancel = %d: %s", code, body)
	}
	rig.db.mu.Lock()
	var got, other bool
	for _, m := range rig.db.messages[id] {
		switch m.N {
		case 2:
			got = !m.Queued && m.CompletedAt.Valid && m.Failure == "cancelled" && m.Error == cancelledQueuedError
		case 3:
			other = m.Queued
		}
	}
	rig.db.mu.Unlock()
	if !got || !other {
		t.Errorf("stored: message 2 settled = %v, message 3 still queued = %v, want both", got, other)
	}
	if code, _ := rig.cancelRec(t, rig.project, cid, 2); code != http.StatusConflict {
		t.Errorf("repeat = %d, want 409", code)
	}
	if code, _ := rig.cancelRec(t, rig.project, cid, 99); code != http.StatusNotFound {
		t.Errorf("unknown = %d, want 404", code)
	}
	rig.db.mu.Lock()
	c := rig.db.convs[id]
	c.Status = SessionStopped
	rig.db.convs[id] = c
	rig.db.mu.Unlock()
	if code, _ := rig.cancelRec(t, rig.project, cid, 3); code != http.StatusConflict {
		t.Errorf("a stopped session = %d, want 409", code)
	}
}

// A cancelled message was never unsent work the conversation lost: stopping
// the session afterwards does not report it as "not sent".
func TestCancelQueuedIsNotCountedAsUnsentOnStop(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, false, "one")
	two := s.send(t, "held two", attachment())
	if _, err := s.run.cancelQueued(two); err != nil {
		t.Fatal(err)
	}
	if !s.run.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, s.run)
	if errs := strings.Join(s.store.lastSummary(t).Errors, "|"); strings.Contains(errs, "were not sent") {
		t.Errorf("errors = %q, want the cancelled message left out of the unsent count", errs)
	}
}

// An idle session whose new message waits for the provider's slot, behind
// another session's turn: once the drive loop has handled the cancel the
// wait is withdrawn (the line has moved on, nothing will be granted later for
// no turn) and the session is idle rather than stored as running when the
// slot frees.
func TestCancelQueuedWithdrawsAWaitForASlot(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	kicks := kickHook(rig)
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	key := uuidString(provider)
	b := rig.startOn(t, "b", provider, &one)
	rig.waitTurnStarted(t)
	sb := rig.launcher.all()[0]
	h.complete(sb)
	waitUntil(t, "b is idle", func() bool {
		running, _ := rig.runner.slots.counts(key)
		return running == 0 && settledIdle(b)
	})
	a := rig.startOn(t, "a", provider, &one)
	waitUntil(t, "a holds the slot", func() bool {
		running, _ := rig.runner.slots.counts(key)
		return running == 1 && len(rig.launcher.all()) == 2
	})
	turnOpenOn(t, a)
	two, err := b.sendMessage(context.Background(), "waits", "u1", nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	// sendMessage answers once the drive loop has asked for the slot.
	if _, waiting := rig.runner.slots.counts(key); waiting != 1 {
		t.Fatalf("waiting = %d, want b's wait in the line", waiting)
	}
	if _, err := b.cancelQueued(two.N); err != nil {
		t.Fatal(err)
	}
	awaitKick(t, kicks, b.idStr)
	if _, waiting := rig.runner.slots.counts(key); waiting != 0 {
		t.Errorf("waiting = %d after the cancel, want the wait withdrawn", waiting)
	}
	if !settledIdle(b) {
		t.Error("after the cancel b still has a message in flight or a wait for a slot, want it settled idle")
	}
	h.complete(rig.launcher.all()[1])
	if got := sentIDs(sb); len(got) != 1 {
		t.Errorf("b's harness was sent %v, want only message 1", got)
	}
}

// gate parks the drive loop of one session at a dispatch stage until the
// test releases it. It is armed for one pass at a time, so a test can let a
// first dispatch through and catch a later one.
type gate struct {
	mu      sync.Mutex
	stage   string
	id      string
	reached chan struct{}
	release chan struct{}
}

func newGate(rig *convRig) *gate {
	g := &gate{}
	h := func(r *sessionRun, at string) {
		g.mu.Lock()
		hit := g.reached != nil && at == g.stage && r.idStr == g.id
		reached, release := g.reached, g.release
		if hit {
			g.reached = nil
		}
		g.mu.Unlock()
		if hit {
			close(reached)
			<-release
		}
	}
	rig.runner.dispatchHook.Store(&h)
	return g
}

// arm makes the next dispatch of session id that reaches stage park; the
// returned channels say it has and let it go on.
func (g *gate) arm(id, stage string) (reached <-chan struct{}, release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.id, g.stage = id, stage
	r, rel := make(chan struct{}), make(chan struct{})
	g.reached, g.release = r, rel
	return r, func() { close(rel) }
}

// A cancel races a dispatch of the same message. The two are serialised by
// the run's lock, so exactly one wins: a cancel that lands before the message
// is chosen settles it and nothing is ever sent; one that lands after it was
// marked sent (before it reaches the harness) is refused with errMessageSent
// and the message is sent. No sleeps: the drive loop is parked at each point.
func TestCancelQueuedRacesADispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stage      string
		wantErr    error
		wantInSent bool
	}{
		{"select", nil, false},
		{"send", errMessageSent, true},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			s := newSendNowRig(t, false, "one")
			reached, release := newGate(s.convRig).arm(s.run.idStr, tc.stage)
			type sent struct {
				p   LabPrompt
				err error
			}
			res := make(chan sent, 1)
			go func() {
				p, err := s.run.sendMessage(context.Background(), "contended", "u1", nil, nil, false)
				res <- sent{p, err}
			}()
			<-reached
			// The message is accepted (stage select: not chosen yet; stage
			// send: chosen and marked sent), the drive loop is parked.
			_, err := s.run.cancelQueued(2)
			release()
			if got := <-res; got.err != nil {
				t.Fatal(got.err)
			}
			if tc.wantErr == nil && err != nil || tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("cancel at %s = %v, want %v", tc.stage, err, tc.wantErr)
			}
			waitUntil(t, "the dispatch has settled", func() bool {
				return strings.Contains(s.sent(), s.ids(2)) == tc.wantInSent
			})
			if tc.wantInSent {
				if live := liveRequestOf(s.run, 2, nil); live.done {
					t.Error("a message that went to the harness reads as cancelled")
				}
			} else {
				waitUntil(t, "the cancellation is stored", func() bool { return s.storedCancelled(2) })
			}
		})
	}
}

// A cancel races the grant of the provider slot a waiting message needs. The
// drive loop is parked as it is about to dispatch: a cancel that lands first
// wins (the message is never sent, the slot goes back, the session is idle);
// one that lands once the message is marked sent is refused errMessageSent.
func TestCancelQueuedRacesASlotGrant(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"select", "send"} {
		t.Run(stage, func(t *testing.T) {
			one := int32(1)
			rig := newConvRig(t, &sessionPlan{})
			kicks := kickHook(rig)
			g := newGate(rig)
			h := newSerialHarness(func(string) bool { return true })
			h.install(rig.launcher)
			provider, err := newUUID()
			if err != nil {
				t.Fatal(err)
			}
			key := uuidString(provider)
			b := rig.startOn(t, "b", provider, &one)
			rig.waitTurnStarted(t)
			sb := rig.launcher.all()[0]
			h.complete(sb)
			waitUntil(t, "b is idle", func() bool {
				running, _ := rig.runner.slots.counts(key)
				return running == 0 && settledIdle(b)
			})
			a := rig.startOn(t, "a", provider, &one)
			waitUntil(t, "a holds the slot", func() bool {
				running, _ := rig.runner.slots.counts(key)
				return running == 1 && len(rig.launcher.all()) == 2
			})
			turnOpenOn(t, a)
			// The next dispatch of b is the grant.
			reached, release := g.arm(b.idStr, stage)
			two, err := b.sendMessage(context.Background(), "waits", "u1", nil, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			h.complete(rig.launcher.all()[1]) // a's turn ends: b's slot is granted
			<-reached
			_, cerr := b.cancelQueued(two.N)
			release()
			switch stage {
			case "select":
				if cerr != nil {
					t.Fatalf("cancel before the dispatch chose = %v, want it to win", cerr)
				}
				awaitKick(t, kicks, b.idStr)
				if got := sentIDs(sb); len(got) != 1 {
					t.Errorf("b's harness was sent %v, want only message 1", got)
				}
			case "send":
				if !errors.Is(cerr, errMessageSent) {
					t.Fatalf("cancel after the dispatch marked it sent = %v, want %v", cerr, errMessageSent)
				}
				waitUntil(t, "message 2 is sent", func() bool { return len(sentIDs(sb)) == 2 })
			}
		})
	}
}
