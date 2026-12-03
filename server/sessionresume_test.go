package server

import (
	"encoding/json"
	"errors"
	"github.com/andrewmyhre/huddle/settings"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests cover how a queued message gets sent when its session
// is not running (IMM-2209): the automatic resume retries a refusal for now
// after a backoff and never gives up, gives up on a refusal that will not
// change by unqueueing the messages as not sent, and runs at most
// maxConcurrentResumes at once. They also cover the server's belt for a
// harness that misses PromptConsumed, and the failure a stop leaves on a
// turn it cut off.

// TestResumeRefusalLasts: which resume refusals give the queued messages up.
func TestResumeRefusalLasts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"provider deleted", huma.Error409Conflict("the conversation's provider has been deleted, so it cannot be resumed"), true},
		{"ended", huma.Error409Conflict(errSessionEnded.Error() + " (stopped) and cannot be resumed"), true},
		{"model not allowed", huma.Error403Forbidden("the model is not allowed"), true},
		{"project gone", huma.Error404NotFound("no such project"), true},
		{"harness still running", huma.Error409Conflict(errHarnessStillRunning.Error()), false},
		{"running elsewhere", huma.Error409Conflict(errRunningElsewhere.Error()), false},
		{"cannot launch", huma.Error503ServiceUnavailable(errSessionsUnavailable.Error()), false},
		{"internal", huma.Error500InternalServerError("boom"), false},
		{"rate limited", huma.Error429TooManyRequests("slow down"), false},
		{"no status", errors.New("connection refused"), false},
	} {
		if got := resumeRefusalLasts(tc.err); got != tc.want {
			t.Errorf("%s: lasts = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestSessionResumeRetriesUntilSettled: a resume refused for now is
// tried again after a backoff that doubles, until it settles.
func TestSessionResumeRetriesUntilSettled(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	var mu sync.Mutex
	var calls []time.Time
	done := make(chan struct{})
	rig.runner.mu.Lock()
	rig.runner.resumeBackoff, rig.runner.resumeBackoffMax = 30*time.Millisecond, time.Second
	rig.runner.autoResume = func(string) resumeOutcome {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, time.Now())
		if len(calls) < 3 {
			return resumeRetry
		}
		close(done)
		return resumeSettled
	}
	rig.runner.mu.Unlock()
	rig.runner.resumeLater("x", nil, 0)
	select {
	case <-done:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("not settled")
	}
	waitRunner(t, rig.runner, 5*time.Second)
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 3 {
		t.Fatalf("resumes = %d, want 3 (two refusals, then settled)", len(calls))
	}
	if gap := calls[1].Sub(calls[0]); gap < 25*time.Millisecond {
		t.Errorf("first retry after %v, want the 30ms backoff", gap)
	}
	if gap := calls[2].Sub(calls[1]); gap < 55*time.Millisecond {
		t.Errorf("second retry after %v, want the doubled 60ms backoff", gap)
	}
}

// TestSessionResumeBackoffCaps: the backoff doubles and stops at its cap.
func TestSessionResumeBackoffCaps(t *testing.T) {
	t.Parallel()
	c := newSessionRunner(nil, nil)
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute}
	for i, w := range want {
		if got := c.backoff(i + 1); got != w {
			t.Errorf("backoff(%d) = %v, want %v", i+1, got, w)
		}
	}
	if got := c.backoff(1000); got != time.Minute {
		t.Errorf("backoff(1000) = %v, want the one-minute cap", got)
	}
}

// waitRunner waits for c's goroutines, failing t after limit rather than
// hanging.
func waitRunner(t *testing.T, c *sessionRunner, limit time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() { c.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(limit):
		t.Errorf("the runner's goroutines did not finish within %v", limit)
	}
}

// TestSessionResumesAtMostFourAtOnce: a server start with more
// sessions to resume than maxConcurrentResumes runs that many at once.
func TestSessionResumesAtMostFourAtOnce(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	var mu sync.Mutex
	running, peak, total := 0, 0, 0
	gate := make(chan struct{})
	var openGate sync.Once
	// Opened on every exit, a failed assertion included, so no resume is
	// left blocked on it.
	t.Cleanup(func() { openGate.Do(func() { close(gate) }) })
	rig.runner.mu.Lock()
	rig.runner.autoResume = func(string) resumeOutcome {
		mu.Lock()
		running++
		total++
		peak = max(peak, running)
		mu.Unlock()
		<-gate
		mu.Lock()
		running--
		mu.Unlock()
		return resumeSettled
	}
	rig.runner.mu.Unlock()
	for i := range maxConcurrentResumes + 2 {
		rig.runner.resumeLater(string(rune('a'+i)), nil, 0)
	}
	// >= so a missing cap fails the count below, as an assertion, instead
	// of never matching.
	waitUntil(t, "the first resumes running", func() bool { mu.Lock(); defer mu.Unlock(); return running >= maxConcurrentResumes })
	// Give the other two the chance to start, which they must not take.
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	if running != maxConcurrentResumes {
		t.Errorf("running = %d, want %d", running, maxConcurrentResumes)
	}
	mu.Unlock()
	openGate.Do(func() { close(gate) })
	waitRunner(t, rig.runner, 5*time.Second)
	mu.Lock()
	defer mu.Unlock()
	if peak != maxConcurrentResumes || total != maxConcurrentResumes+2 {
		t.Errorf("peak %d of %d resumes, want peak %d and all of them", peak, total, maxConcurrentResumes)
	}
}

// TestSessionResumeSlotHeldUntilHello: an automatic resume keeps its
// slot until the resumed harness says Hello, so the cap bounds launches,
// not only the calls that start them.
func TestSessionResumeSlotHeldUntilHello(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	rig.launcher.noHello = true
	r := rig.start(t, "one")
	rig.runner.mu.Lock()
	rig.runner.resumeSlots = make(chan struct{}, 1)
	calls := make(chan string, 2)
	rig.runner.autoResume = func(id string) resumeOutcome { calls <- id; return resumeSettled }
	rig.runner.mu.Unlock()
	// r is in active and never says Hello: the first resume holds the one
	// slot while r runs, so the second waits.
	rig.runner.resumeLater(r.idStr, nil, 0)
	if got := <-calls; got != r.idStr {
		t.Fatalf("first resume = %s", got)
	}
	rig.runner.resumeLater("other", nil, 0)
	select {
	case id := <-calls:
		t.Fatalf("%s resumed while the slot waits for a Hello", id)
	case <-time.After(100 * time.Millisecond):
	}
	rig.launcher.all()[0].end(nil)
	waitDone(t, r)
	select {
	case <-calls:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the second resume never ran")
	}
}

// TestSessionResumeSlotFreedAtHello: the slot goes back as soon as the
// resumed harness says Hello, while its run goes on.
func TestSessionResumeSlotFreedAtHello(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	r := rig.start(t, "one")
	waitUntil(t, "hello", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.helloed })
	rig.runner.mu.Lock()
	rig.runner.resumeSlots = make(chan struct{}, 1)
	calls := make(chan string, 2)
	rig.runner.autoResume = func(id string) resumeOutcome { calls <- id; return resumeSettled }
	rig.runner.mu.Unlock()
	rig.runner.resumeLater(r.idStr, nil, 0)
	<-calls
	rig.runner.resumeLater("other", nil, 0)
	select {
	case <-calls:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the second resume waited for a run whose harness had said Hello")
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
}

// queueOn ends session c idle with a second message stored queued,
// as a previous launch left it, and returns its id.
func (rig *convAPIRig) queueOn(t *testing.T, text string) (string, pgtype.UUID) {
	t.Helper()
	c := rig.create(t, "first")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	var id pgtype.UUID
	if err := id.Scan(c.ID); err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	rig.db.messages[id] = append(rig.db.messages[id], sqlc.SessionMessage{
		SessionID: id, N: 2, PromptID: "conv-" + c.ID + "-2", Prompt: text, CreatedBy: "u1",
		SentAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, Queued: true,
	})
	rig.db.mu.Unlock()
	return c.ID, id
}

// TestSessionAPIGivesUpQueuedOnALastingRefusal: a resume refused for
// good (the provider was deleted) unqueues the message as never sent, says
// why on the summary, and does not retry; the session then reads with
// nothing queued, which ends a client's wait.
func TestSessionAPIGivesUpQueuedOnALastingRefusal(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "left queued")
	launches := len(rig.launcher.all())
	rig.db.mu.Lock()
	row := rig.db.convs[id]
	row.ProviderID = pgtype.UUID{}
	rig.db.convs[id] = row
	rig.db.mu.Unlock()

	if got := rig.api.resumeQueued(cid); got != resumeSettled {
		t.Errorf("outcome = %v, want settled (no retry)", got)
	}
	out := rig.get(t, cid).Body
	if m := out.Messages[1]; m.Queued || m.CompletedAt != nil {
		t.Errorf("message 2 = %+v, want not queued and never answered", m)
	}
	if out.Conversation.Status != SessionIdle {
		t.Errorf("status = %s, want idle as it was", out.Conversation.Status)
	}
	rig.db.mu.Lock()
	var s LabRunSummary
	err := json.Unmarshal(rig.db.convs[id].Summary, &s)
	rig.db.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if n := len(s.Errors); n == 0 || !strings.Contains(s.Errors[n-1], "not sent") || !strings.Contains(s.Errors[n-1], "provider has been deleted") {
		t.Errorf("summary errors = %v, want why the message was not sent", s.Errors)
	}
	if got := len(rig.launcher.all()); got != launches {
		t.Errorf("launches = %d, want %d (none)", got, launches)
	}
}

// TestSessionAPIResumeOutcomes: a session gone or ended settles,
// and a failed read of it is for now.
func TestSessionAPIResumeOutcomes(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "left queued")
	rig.db.mu.Lock()
	rig.db.getErr = errors.New("connection reset")
	rig.db.mu.Unlock()
	if got := rig.api.resumeQueued(cid); got != resumeRetry {
		t.Errorf("read failed: outcome = %v, want a retry", got)
	}
	rig.db.mu.Lock()
	rig.db.getErr = nil
	row := rig.db.convs[id]
	row.Status = SessionStopped
	rig.db.convs[id] = row
	rig.db.mu.Unlock()
	if got := rig.api.resumeQueued(cid); got != resumeSettled {
		t.Errorf("stopped: outcome = %v, want settled", got)
	}
	if got := rig.api.resumeQueued("00000000-0000-4000-8000-000000000999"); got != resumeSettled {
		t.Errorf("gone: outcome = %v, want settled", got)
	}
}

// TestSessionAPIRetriesWhileAHarnessStillRuns: a resume refused because
// a harness of the session still runs keeps the message queued and is
// for now; once the harness is gone, as when the old pod of a rolling deploy
// terminates, the runner's retry sends it.
func TestSessionAPIRetriesWhileAHarnessStillRuns(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, _ := rig.queueOn(t, "left queued")
	launches := len(rig.launcher.all())
	rig.launcher.mu.Lock()
	rig.launcher.extraLive = []string{"old-pod-harness"}
	rig.launcher.mu.Unlock()

	if got := rig.api.resumeQueued(cid); got != resumeRetry {
		t.Fatalf("outcome = %v, want a retry", got)
	}
	if m := rig.get(t, cid).Body.Messages[1]; !m.Queued {
		t.Fatalf("message 2 = %+v, want still queued", m)
	}

	rig.api.runner.mu.Lock()
	rig.api.runner.resumeBackoff, rig.api.runner.resumeBackoffMax = 20*time.Millisecond, 40*time.Millisecond
	rig.api.runner.autoResume = rig.api.resumeQueued
	rig.api.runner.mu.Unlock()
	rig.api.runner.resumeLater(cid, nil, 0)
	if !pollFor(loadFactor*5*time.Second, func() bool { return strings.Contains(rig.logs.String(), "refused for now; retrying") }) {
		t.Error("the refusal was not retried")
	}
	if got := len(rig.launcher.all()); got != launches {
		t.Fatalf("launched while the old harness runs: %d launches, want %d", got, launches)
	}
	rig.launcher.mu.Lock()
	rig.launcher.extraLive = nil
	rig.launcher.mu.Unlock()
	out := rig.waitTurns(t, cid, 2)
	if m := out.Body.Messages[1]; m.Queued || m.Reply != "answer 2" {
		t.Errorf("message 2 = %+v, want sent and answered once the harness was gone", m)
	}
}

// TestSessionBeltConsumesOnSuccess: from a harness that advertises
// prompt_consumed and never sends it, a successful TurnCompleted naming the
// message takes it in: consumed_at is stored, its turn id kept and its
// start written.
func TestSessionBeltConsumesOnSuccess(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(nil)
	h.noConsumed = true
	h.install(rig.launcher)
	r := rig.start(t, "one")
	waitUntil(t, "message 1 completed", func() bool { return liveMessage(t, r, 1).CompletedAt != nil })
	if m := liveMessage(t, r, 1); m.Queued || m.ConsumedAt == nil || m.TurnID != "uuid-1" || m.Success == nil || !*m.Success {
		t.Errorf("message 1 = %+v, want taken in, answered, turn uuid-1", m)
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	if len(rig.store.consumes) != 1 || rig.store.consumes[0].N != 1 {
		t.Errorf("consume writes = %+v, want message 1's", rig.store.consumes)
	}
	if len(rig.store.starts) != 1 || rig.store.starts[0].TurnID != "uuid-1" {
		t.Errorf("start writes = %+v, want message 1's skipped one, made up", rig.store.starts)
	}
}

// TestSessionBeltRunsAStartedTurnOnce: from a harness that never sends
// PromptConsumed, a message whose turn started before a shutdown is not
// kept queued for the next launch (it would run twice): it completes
// interrupted, with its turn.
func TestSessionBeltRunsAStartedTurnOnce(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(id string) bool { return strings.HasSuffix(id, "-1") })
	h.noConsumed = true
	h.install(rig.launcher)
	r := rig.start(t, "one")
	rig.waitTurnStarted(t)
	rig.cancel()
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionInterrupted)
	m := liveMessage(t, r, 1)
	if m.Queued || m.CompletedAt == nil || m.TurnID != "uuid-1" || m.ConsumedAt == nil || m.Failure != failureInterrupted {
		t.Errorf("message 1 = %+v, want completed interrupted with its turn, not queued", m)
	}
	for _, s := range rig.store.storedMessages() {
		if s.Queued {
			t.Errorf("stored message %d still queued: it would run again", s.N)
		}
	}
}

// TestSessionStopFailures: a turn a stop cut off fails stopped when a
// person stopped the session and interrupted when the server ended the
// harness, in the stored message and the stored event alike.
func TestSessionStopFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		byPerson   bool
	}{
		{"person", failureStopped, true},
		{"shutdown", failureInterrupted, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newConvRig(t, &sessionPlan{})
			h := newSerialHarness(func(id string) bool { return strings.HasSuffix(id, "-1") })
			h.install(rig.launcher)
			r := rig.start(t, "one")
			rig.waitTurnStarted(t)
			if tc.byPerson {
				if !r.requestStop() {
					t.Fatal("stop refused")
				}
			} else {
				rig.cancel()
			}
			waitDone(t, r)
			if m := liveMessage(t, r, 1); m.Failure != tc.want {
				t.Errorf("message 1 failure = %q, want %q", m.Failure, tc.want)
			}
			rig.store.mu.Lock()
			defer rig.store.mu.Unlock()
			if n := len(rig.store.complete); n != 1 || rig.store.complete[0].Failure != tc.want {
				t.Errorf("complete writes = %+v, want one with failure %q", rig.store.complete, tc.want)
			}
			wantEvent := map[string]string{failureStopped: "TURN_FAILURE_STOPPED", failureInterrupted: "TURN_FAILURE_INTERRUPTED"}[tc.want]
			found := false
			for _, e := range rig.store.events {
				if e.Kind == "turn_completed" && strings.Contains(string(e.Event), wantEvent) {
					found = true
				}
			}
			if !found {
				t.Errorf("no stored turn_completed with %s", wantEvent)
			}
		})
	}
}

// TestSettleKeepsAStopFailure: a stop's failure is kept on any failed turn,
// structured or not, and dropped from a turn that succeeded.
func TestSettleKeepsAStopFailure(t *testing.T) {
	t.Parallel()
	for _, f := range []harnessv1.TurnFailure{harnessv1.TurnFailure_TURN_FAILURE_STOPPED, harnessv1.TurnFailure_TURN_FAILURE_INTERRUPTED, harnessv1.TurnFailure_TURN_FAILURE_TURN_INTERRUPTED} {
		failed := &harnessv1.TurnCompleted{TurnId: "t", PromptId: "p", Error: "stopped", Failure: f}
		if got := settleStructuredTurn(nil, failed, true).tc.GetFailure(); got != f {
			t.Errorf("unstructured failed turn with %v kept %v", f, got)
		}
		ok := &harnessv1.TurnCompleted{TurnId: "t", PromptId: "p", Success: true, Failure: f}
		if got := settleStructuredTurn(nil, ok, true).tc.GetFailure(); got != harnessv1.TurnFailure_TURN_FAILURE_UNSPECIFIED {
			t.Errorf("successful turn kept failure %v", got)
		}
	}
	if got := failureName(harnessv1.TurnFailure_TURN_FAILURE_STOPPED); got != "stopped" {
		t.Errorf("failureName(STOPPED) = %q", got)
	}
	if got := failureName(harnessv1.TurnFailure_TURN_FAILURE_INTERRUPTED); got != "interrupted" {
		t.Errorf("failureName(INTERRUPTED) = %q", got)
	}
	// IMM-2026: a turn cut short on request is stored as "turn_interrupted", not "interrupted".
	if got := failureName(harnessv1.TurnFailure_TURN_FAILURE_TURN_INTERRUPTED); got != "turn_interrupted" {
		t.Errorf("failureName(TURN_INTERRUPTED) = %q", got)
	}
}

// TestSessionAPINeverResumesSingleReply: a single-reply session
// (IMM-2222) left with a queued message is never resumed to send it; the
// message is unqueued as never sent and the summary says why.
func TestSessionAPINeverResumesSingleReply(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "left queued")
	launches := len(rig.launcher.all())
	rig.db.mu.Lock()
	row := rig.db.convs[id]
	row.SingleReply = true
	rig.db.convs[id] = row
	rig.db.mu.Unlock()

	if got := rig.api.resumeQueued(cid); got != resumeSettled {
		t.Errorf("outcome = %v, want settled (no retry)", got)
	}
	out := rig.get(t, cid).Body
	if m := out.Messages[1]; m.Queued || m.CompletedAt != nil {
		t.Errorf("message 2 = %+v, want not queued and never answered", m)
	}
	rig.db.mu.Lock()
	var s LabRunSummary
	err := json.Unmarshal(rig.db.convs[id].Summary, &s)
	rig.db.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if n := len(s.Errors); n == 0 || !strings.Contains(s.Errors[n-1], "not sent") || !strings.Contains(s.Errors[n-1], "single-reply") {
		t.Errorf("summary errors = %v, want why the message was not sent", s.Errors)
	}
	if got := len(rig.launcher.all()); got != launches {
		t.Errorf("launches = %d, want %d (none)", got, launches)
	}
}

// TestSessionAPIResumesAnInterruptedSingleReply: a single-reply
// session left interrupted with a message queued is one a restart found
// waiting in its provider's line with no pod (IMM-2438; nothing else leaves
// a single-reply session interrupted), so it is relaunched to answer
// its message, unlike an idle one with a queued message
// (TestSessionAPINeverResumesSingleReply).
// Kills: dropping the `row.Status != SessionInterrupted` exception
// gives the message up as never sent (no launch, assertion).
func TestSessionAPIResumesAnInterruptedSingleReply(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "left queued")
	launches := len(rig.launcher.all())
	rig.db.mu.Lock()
	row := rig.db.convs[id]
	row.SingleReply, row.Status = true, SessionInterrupted
	rig.db.convs[id] = row
	rig.db.mu.Unlock()

	if got := rig.api.resumeQueued(cid); got != resumeSettled {
		t.Errorf("outcome = %v, want settled", got)
	}
	waitUntil(t, "relaunched", func() bool { return len(rig.launcher.all()) == launches+1 })
	waitUntil(t, "its message sent", func() bool { return len(rig.launcher.all()[launches].promptList()) >= 1 })
	if got := sentIDs(rig.launcher.all()[launches]); got[len(got)-1] != "conv-"+cid+"-2" {
		t.Errorf("sent %v, want the queued message 2 last", got)
	}
}

// TestSingleReplyInterruptedIsNotResumed: a single-reply session a
// shutdown interrupts before the agent took its first message in ends
// failed with end reason interrupted (IMM-2222), not interrupted, so no
// server start resumes it; its message is unqueued as never sent.
func TestSingleReplyInterruptedIsNotResumed(t *testing.T) {
	t.Parallel()
	store := &fakeConvStore{gen: 1}
	// The serial gate is full, so Launch waits until the shutdown cancels
	// it: the message is never sent, let alone taken in.
	serial := make(chan struct{}, 1)
	serial <- struct{}{}
	rig := newSingleReplyRig(t, &sessionPlan{}, store, singleReplyOpts{serial: serial})
	rig.cancel()
	rig.waitFinished(t)
	if got := strings.Join(store.statusList(), ","); got != "running,failed" {
		t.Errorf("statuses = %s, want running,failed", got)
	}
	if s := store.lastSummary(t); s.EndReason != SessionEndInterrupted {
		t.Errorf("end reason = %q, want %q", s.EndReason, SessionEndInterrupted)
	}
	store.mu.Lock()
	unqueues, consumes := len(store.unqueues), len(store.consumes)
	store.mu.Unlock()
	if consumes != 0 {
		t.Errorf("consume writes = %d, want 0: the agent never took it in", consumes)
	}
	if unqueues != 1 {
		t.Errorf("unqueues = %d, want 1: the message is never sent", unqueues)
	}
}

// TestSessionAPIEmptyResumeSettles: an automatic resume that finds
// nothing queued any more (sent by a person's resume during its backoff,
// or given up) launches nothing and settles, leaving the session as
// it was. Launched, it would have nothing to send, never arm its idle
// timer and hold a harness until the deadline.
func TestSessionAPIEmptyResumeSettles(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, id := rig.queueOn(t, "sent meanwhile")
	launches := len(rig.launcher.all())
	rig.db.mu.Lock()
	rig.db.messages[id][1].Queued = false
	before := rig.db.convs[id]
	rig.db.mu.Unlock()

	if got := rig.api.resumeQueued(cid); got != resumeSettled {
		t.Errorf("outcome = %v, want settled (no retry)", got)
	}
	if got := len(rig.launcher.all()); got != launches {
		t.Errorf("launches = %d, want %d (none)", got, launches)
	}
	if r := rig.api.runner.activeSession(cid); r != nil {
		t.Error("a run is active for a resume with nothing to send")
	}
	rig.db.mu.Lock()
	after := rig.db.convs[id]
	rig.db.mu.Unlock()
	if after.Status != before.Status || after.Status != SessionIdle {
		t.Errorf("status = %s, want %s as it was", after.Status, before.Status)
	}
}

// TestSessionNoHelloCountResets: the no-Hello count is of launches in
// a row. A run that said Hello and ended with nothing queued resets it, and
// so does one that ended with nothing to resume (failed), so the count
// lives only while retries are pending and a healthy run in between gives
// a later broken launch its full set of retries again.
func TestSessionNoHelloCountResets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		noHello bool
		resume  bool
		end     string
	}{
		{"a run that said hello, nothing queued", false, false, SessionIdle},
		{"a launch that failed, nothing to resume", true, false, SessionFailed},
		// Resumable, but nothing left to send: no retry is pending. (The
		// API no longer launches such a resume; the runner is called
		// directly.)
		{"a resume that never said hello, nothing queued", true, true, SessionIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newConvRig(t, &sessionPlan{})
			rig.launcher.noHello = tc.noHello
			id, err := newUUID()
			if err != nil {
				t.Fatal(err)
			}
			for range 5 {
				rig.runner.noteNoHello(uuidString(id))
			}
			p := labPlan{
				cfg:     LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
				env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
				secret:  []byte(convSecret),
				harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
			}
			row := sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: rig.store.claim()}
			var r *sessionRun
			if tc.resume {
				r, _, err = rig.runner.resumeSession(row, p, "", nil, sessionResume{from: SessionIdle})
			} else {
				r, err = rig.runner.startSession(row, p, "hello", nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "launched", func() bool { return len(rig.launcher.all()) == 1 })
			if !tc.noHello {
				rig.waitCompleted(t, 1)
			}
			rig.launcher.all()[0].end(nil)
			waitDone(t, r)
			if s := rig.store.statusList(); s[len(s)-1] != tc.end {
				t.Fatalf("statuses = %v, want %s last", s, tc.end)
			}
			rig.runner.mu.Lock()
			n, kept := rig.runner.noHello[uuidString(id)]
			rig.runner.mu.Unlock()
			if kept {
				t.Errorf("launches in a row without Hello = %d, want the entry gone", n)
			}
		})
	}
}

// TestSessionResumeHelloTimeout: a resumed session's harness that
// runs but never says Hello is stopped after helloTimeout, so it
// gives its resume slot back, and the launch counts as one that never said
// Hello: the session keeps its status and queued message and is
// retried after a backoff. A first launch has the same bound since
// IMM-2201, and fails the session instead.
func TestSessionResumeHelloTimeout(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	rig.launcher.noHello = true
	resumed := make(chan struct{}, 1)
	rig.runner.mu.Lock()
	rig.runner.autoResume = func(string) resumeOutcome { resumed <- struct{}{}; return resumeSettled }
	rig.runner.resumeBackoff, rig.runner.resumeBackoffMax = 20*time.Millisecond, 40*time.Millisecond
	rig.runner.helloTimeout = 100 * time.Millisecond
	rig.runner.mu.Unlock()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	at := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	stored := []sqlc.SessionMessage{{SessionID: id, N: 1, PromptID: "conv-" + uuidString(id) + "-1", Prompt: "waiting", SentAt: at, Queued: true}}
	p := labPlan{
		cfg:     LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:  []byte(convSecret),
		harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
	}
	row := sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: rig.store.claim()}
	r, _, err := rig.runner.resumeSession(row, p, "", nil, sessionResume{from: SessionIdle, messages: stored})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, r)
	if n := rig.launcher.all()[0].stopCount(); n != 1 {
		t.Errorf("stops = %d, want 1: the harness is stopped at the Hello timeout", n)
	}
	rig.assertStatuses(t, SessionRunning, SessionIdle)
	if !strings.Contains(rig.logs.String(), "did not say Hello in time") {
		t.Errorf("logs lack the Hello timeout:\n%s", rig.logs.String())
	}
	rig.store.mu.Lock()
	unqueues := len(rig.store.unqueues)
	rig.store.mu.Unlock()
	if unqueues != 0 {
		t.Errorf("unqueues = %d, want 0: the message stays queued", unqueues)
	}
	rig.runner.mu.Lock()
	n := rig.runner.noHello[uuidString(id)]
	rig.runner.mu.Unlock()
	if n != 1 {
		t.Errorf("launches in a row without Hello = %d, want 1", n)
	}
	select {
	case <-resumed:
	case <-time.After(loadFactor * 2 * time.Second):
		t.Fatal("not retried after the Hello timeout")
	}

	// A new session's launch has the same bound (IMM-2201): nothing
	// else is armed before Hello. It fails the session, saying why,
	// and its first message is unqueued and counted as not sent.
	rig2 := newConvRig(t, &sessionPlan{})
	rig2.launcher.noHello = true
	rig2.runner.mu.Lock()
	rig2.runner.helloTimeout = 50 * time.Millisecond
	rig2.runner.mu.Unlock()
	r2 := rig2.startUnattended(t, false, "hello", nil)
	waitDone(t, r2)
	if n := rig2.launcher.all()[0].stopCount(); n != 1 {
		t.Errorf("new launch: stops = %d, want 1", n)
	}
	rig2.assertStatuses(t, SessionRunning, SessionFailed)
	sum := rig2.store.lastSummary(t)
	errs := strings.Join(sum.Errors, "|")
	if sum.EndReason != SessionEndNoHello || !strings.Contains(errs, "the harness did not say Hello within 50ms and was stopped") || !strings.Contains(errs, "1 queued message(s) were not sent") {
		t.Errorf("new launch: end reason %q, errors %v; want %q, the Hello wait named and the message counted", sum.EndReason, sum.Errors, SessionEndNoHello)
	}
	rig2.store.mu.Lock()
	unqueues2 := len(rig2.store.unqueues)
	rig2.store.mu.Unlock()
	if unqueues2 != 1 {
		t.Errorf("new launch: unqueues = %d, want 1", unqueues2)
	}

	// A resume whose harness said Hello in time is not stopped later.
	rig3 := newConvRig(t, &sessionPlan{})
	rig3.runner.mu.Lock()
	rig3.runner.helloTimeout = 50 * time.Millisecond
	rig3.runner.mu.Unlock()
	row3 := sqlc.Session{ID: id, ProjectID: rig3.project, Status: SessionRunning, Generation: rig3.store.claim()}
	r3, _, err := rig3.runner.resumeSession(row3, p, "hi", nil, sessionResume{from: SessionIdle})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "hello", func() bool { r3.mu.Lock(); defer r3.mu.Unlock(); return r3.helloed })
	time.Sleep(300 * time.Millisecond) // six times the timeout
	if finished(r3) || rig3.launcher.all()[0].stopCount() != 0 {
		t.Error("a resume whose harness said Hello was stopped at the Hello timeout")
	}
	rig3.launcher.all()[0].end(nil)
	waitDone(t, r3)
}

// TestResumeHelloWaitFollowsTheStartDeadline (IMM-2209 review): a resumed
// session's harness has the runtime's start deadline plus a margin to
// say Hello, so a pod the driver still lets start is never stopped for a
// missing Hello. The default follows the default start deadline; a
// configured one replaces it; one that is not positive keeps the default.
func TestResumeHelloWaitFollowsTheStartDeadline(t *testing.T) {
	t.Parallel()
	if got := newSessionRunner(nil, nil).helloTimeout; got <= settings.DefaultKubeStartDeadline {
		t.Errorf("default resume Hello wait = %s, want longer than the default start deadline %s", got, settings.DefaultKubeStartDeadline)
	}
	for _, c := range []struct {
		deadline, want time.Duration
	}{
		{10 * time.Minute, 10*time.Minute + helloMargin},
		{30 * time.Second, 30*time.Second + helloMargin},
		{0, defaultHelloTimeout},
		{-time.Second, defaultHelloTimeout},
	} {
		a := &SessionAPI{runner: newSessionRunner(nil, nil)}
		if got := a.WithStartDeadline(c.deadline).runner.helloTimeout; got != c.want {
			t.Errorf("WithStartDeadline(%s): resume Hello wait = %s, want %s", c.deadline, got, c.want)
		}
	}
}

// TestSessionAPIRetriesWhenBusyWithNoRun (IMM-2466): a background
// resume that finds the resume mark held with no run here (a Stop or Delete
// checking the session, which may refuse) is retried, not settled, so
// the queued message is sent once the mark goes rather than at the next
// restart. Busy with a run here (idle with its harness up) settles: that
// run sends them.
func TestSessionAPIRetriesWhenBusyWithNoRun(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	cid, _ := rig.queueOn(t, "left queued")
	launches := len(rig.launcher.all())
	done, ok := rig.api.runner.beginResume(cid)
	if !ok {
		t.Fatal("could not take the resume mark")
	}
	if got := rig.api.resumeQueued(cid); got != resumeRetry {
		done()
		t.Fatalf("busy with no run: outcome = %v, want a retry", got)
	}
	if n := len(rig.launcher.all()); n != launches {
		t.Errorf("launched while the mark was held: %d, want %d", n, launches)
	}
	// The runner's retry sends it once the mark goes.
	rig.api.runner.mu.Lock()
	rig.api.runner.resumeBackoff, rig.api.runner.resumeBackoffMax = 20*time.Millisecond, 40*time.Millisecond
	rig.api.runner.autoResume = rig.api.resumeQueued
	rig.api.runner.mu.Unlock()
	rig.api.runner.resumeLater(cid, nil, 0)
	// The direct call above logged the first "busy" line; wait for the
	// runner's own attempt, the second, so the mark is released only after
	// a retry has met it.
	waitUntil(t, "the runner's retry to meet the held mark", func() bool {
		return strings.Count(rig.logs.String(), "busy with no run here; retrying") >= 2
	})
	done()
	out := rig.waitTurns(t, cid, 2)
	if m := out.Body.Messages[1]; m.Queued || m.Reply != "answer 2" {
		t.Errorf("message 2 = %+v, want sent once the mark went", m)
	}

	// Idle with its harness up: in flight here, so busy settles.
	c := rig.create(t, "another")
	rig.waitTurns(t, c.ID, 1)
	if rig.api.runner.activeSession(c.ID) == nil {
		t.Fatal("the session is not in flight here (the control)")
	}
	if got := rig.api.resumeQueued(c.ID); got != resumeSettled {
		t.Errorf("busy with a run here: outcome = %v, want settled", got)
	}
}
