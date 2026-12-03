package server

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	hruntime "github.com/andrewmyhre/huddle/harness/runtime"
)

// These tests cover the launch queue (IMM-2438): a session takes its
// provider's slot before its harness pod is launched, waits in the line
// with no pod, launches when it reaches the front, and treats a quota
// refusal as a wait.

// lineLauncher wraps the fake launcher: it counts the pods alive at every
// launch, records the order sessions launched in, notes a launch whose run
// did not hold a granted slot, and refuses launches for quota while told to.
type lineLauncher struct {
	inner  *fakeLabLauncher
	runner *sessionRunner

	mu       sync.Mutex
	order    []string
	attempts int
	maxLive  int
	noSlot   []string
	// maxHeld is the most slots held at any launch; a launch is made under
	// one slot, the launching run's own.
	maxHeld int

	refuse    atomic.Bool
	refuseErr error
	// gate, when set, holds every launch that is not refused until it closes.
	gate chan struct{}
	// times are the instants of the refused launches.
	times []time.Time
	// hang makes every launch that is not refused block until its context
	// ends, as a call to a cluster that does not answer does.
	hang atomic.Bool
}

func newLineLauncher(rig *convRig) *lineLauncher {
	ll := &lineLauncher{inner: rig.launcher, runner: rig.runner, refuseErr: fmt.Errorf("kube: create pod harness-x: %w: pods is forbidden: exceeded quota: harness", hruntime.ErrQuotaExceeded)}
	rig.runner.mu.Lock()
	rig.runner.launcher = ll
	rig.runner.mu.Unlock()
	return ll
}

// live is how many launched pods have not ended.
func (l *lineLauncher) live() int {
	n := 0
	for _, s := range l.inner.all() {
		s.mu.Lock()
		if !s.ended {
			n++
		}
		s.mu.Unlock()
	}
	return n
}

func (l *lineLauncher) Launch(ctx context.Context, spec hruntime.Spec) (LabSession, error) {
	l.mu.Lock()
	l.attempts++
	l.mu.Unlock()
	if l.refuse.Load() {
		l.mu.Lock()
		l.times = append(l.times, time.Now())
		l.mu.Unlock()
		return nil, l.refuseErr
	}
	if l.hang.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if l.gate != nil {
		<-l.gate
	}
	live := l.live()
	run := l.runner.activeSession(spec.SessionID)
	granted := run != nil && run.slotWait.Load().isGranted()
	held := 0
	if run != nil {
		held, _ = l.runner.slots.counts(slotKey(run.provider))
	}
	l.mu.Lock()
	l.maxHeld = max(l.maxHeld, held)
	l.order = append(l.order, spec.SessionID)
	l.maxLive = max(l.maxLive, live+1)
	if !granted {
		l.noSlot = append(l.noSlot, spec.SessionID)
	}
	l.mu.Unlock()
	return l.inner.Launch(ctx, spec)
}

func (l *lineLauncher) snapshot() (order []string, attempts, maxLive int, noSlot []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.order...), l.attempts, l.maxLive, append([]string(nil), l.noSlot...)
}

func (l *lineLauncher) heldAtMost() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.maxHeld
}

// startSingle starts a single-reply session, the kind a client that sends
// thousands at once creates, on provider with limit.
func (rig *convRig) startSingle(t *testing.T, first string, provider pgtype.UUID, limit *int32) *sessionRun {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	p := labPlan{
		cfg:      LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		provider: sqlc.Provider{ID: provider, Name: "p", ConcurrencyLimit: limit},
		env:      map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:   []byte(convSecret),
		harness:  LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
	}
	r, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1, SingleReply: true}, p, first, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func waitAllDone(t *testing.T, runs []*sessionRun) {
	t.Helper()
	deadline := time.After(loadFactor * 60 * time.Second)
	for i, r := range runs {
		select {
		case <-r.finished:
		case <-deadline:
			t.Fatalf("only %d of %d sessions finished", i, len(runs))
		}
	}
}

func countOf(ss []string, want string) int {
	n := 0
	for _, s := range ss {
		if s == want {
			n++
		}
	}
	return n
}

// TestLaunchLineWorksThousandsAtLimitOne: two thousand sessions accepted at
// once on a provider limited to one turn are all worked through, in the
// order they were accepted, none failing at launch. A pod is launched only
// while its run holds the provider's slot, so every launch is made with
// exactly one slot held, its own: one working pod at a time. (A pod whose
// turn is over may still be stopping as the next starts, because the slot
// goes back when the turn completes, not when the pod is gone, so the count
// of pods alive is higher under load; it is logged and bounded loosely.)
// Kills: launching before taking the slot (the old drive) starts all two
// thousand pods at once (maxLive assertion) and with no slot held (held
// assertion); launching without waiting for the grant puts runs in noSlot
// (assertion).
func TestLaunchLineWorksThousandsAtLimitOne(t *testing.T) {
	t.Parallel()
	const n = 2000
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	ll := newLineLauncher(rig)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	// The provider is busy while they arrive, so the line is every session's
	// place by accept time, whatever order their goroutines reached it in.
	hold := rig.runner.slots.acquire(context.Background(), provider, &one)
	<-hold.ready
	t.Cleanup(hold.release)
	runs := make([]*sessionRun, n)
	for i := range runs {
		runs[i] = rig.startSingle(t, fmt.Sprintf("job %d", i), provider, &one)
	}
	waitUntil(t, "every session waits", func() bool { _, w := rig.runner.slots.counts(uuidString(provider)); return w == n })
	if got := len(rig.launcher.all()); got != 0 {
		t.Fatalf("%d pods launched while the provider was busy, want none", got)
	}
	hold.release()
	waitAllDone(t, runs)

	order, _, maxLive, noSlot := ll.snapshot()
	if len(order) != n {
		t.Fatalf("%d pods launched, want %d", len(order), n)
	}
	for i, r := range runs {
		if order[i] != r.idStr {
			t.Fatalf("launch %d was session %s, want %s: the line is first come first served", i, order[i], r.idStr)
		}
	}
	if len(noSlot) != 0 {
		t.Errorf("%d launches were made without the run holding its slot", len(noSlot))
	}
	if held := ll.heldAtMost(); held != 1 {
		t.Errorf("up to %d slots were held at a launch, want exactly the launching run's one", held)
	}
	if maxLive > 16 {
		t.Errorf("up to %d pods were alive at once, want a handful (one working, the rest stopping)", maxLive)
	}
	statuses := rig.store.statusList()
	if got := countOf(statuses, SessionStopped); got != n {
		t.Errorf("%d sessions ended stopped, want %d", got, n)
	}
	if got := countOf(statuses, SessionFailed); got != 0 {
		t.Errorf("%d sessions failed, want none", got)
	}
	t.Logf("pods alive at most %d, statuses written %d", maxLive, len(statuses))
}

// TestWaitingSessionsHoldNoPodAndLittleMemory: sessions waiting in line have
// launched nothing, and each costs only its run. The heap per waiting run is
// logged for the PR and bounded loosely, so a change that starts holding
// something large per waiter shows up.
func TestWaitingSessionsHoldNoPodAndLittleMemory(t *testing.T) {
	t.Parallel()
	const n = 1000
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	ll := newLineLauncher(rig)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	hold := rig.runner.slots.acquire(context.Background(), provider, &one)
	<-hold.ready
	t.Cleanup(hold.release)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := range n {
		rig.startSingle(t, fmt.Sprintf("job %d", i), provider, &one)
	}
	waitUntil(t, "every session waits", func() bool {
		_, w := rig.runner.slots.counts(uuidString(provider))
		return w == n
	})
	runtime.GC()
	runtime.ReadMemStats(&after)
	if got := len(rig.launcher.all()); got != 0 {
		t.Errorf("%d pods launched while %d sessions wait, want none", got, n)
	}
	if _, attempts, _, _ := ll.snapshot(); attempts != 0 {
		t.Errorf("%d launch attempts while waiting, want none", attempts)
	}
	per := (int64(after.HeapAlloc) - int64(before.HeapAlloc)) / n
	t.Logf("waiting runs: %d, heap per waiting run about %d bytes", n, per)
	if per > 256<<10 {
		t.Errorf("heap per waiting run = %d bytes, want under 256 KiB", per)
	}
}

// TestQuotaRefusedLaunchWaitsAndRetries: a launch the cluster's quota
// refuses is no failure: the session reads queued, holds no slot while it
// waits, says why once, retries without end (a session has no bound, unlike
// a dispatched child), and runs to completion once there is room.
// Kills: treating the refusal as an error (the old path) ends it failed
// (assertion); holding the slot through the wait leaves running at 1
// (assertion); a bound on a session's wait ends it failed once childQuotaWait
// passes (assertion, the retry count stops growing).
func TestQuotaRefusedLaunchWaitsAndRetries(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]error{
		"the driver's marked refusal": fmt.Errorf("kube: create pod harness-x: %w: forbidden: exceeded quota: harness", hruntime.ErrQuotaExceeded),
		"a refusal known by its text": errors.New(`kube: create pod: pods "harness-x" is forbidden: exceeded quota: harness, requested: pods=1`),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			one := int32(1)
			rig := newConvRig(t, &sessionPlan{})
			ll := newLineLauncher(rig)
			ll.refuseErr = refusal
			ll.refuse.Store(true)
			rig.runner.quotaBackoff, rig.runner.quotaBackoffMax = time.Millisecond, 3*time.Millisecond
			rig.runner.childQuotaWait = 5 * time.Millisecond
			provider, err := newUUID()
			if err != nil {
				t.Fatal(err)
			}
			r := rig.startSingle(t, "work", provider, &one)
			waitUntil(t, "retries", func() bool { _, a, _, _ := ll.snapshot(); return a >= 8 })
			time.Sleep(30 * time.Millisecond)
			select {
			case <-r.finished:
				t.Fatalf("the session ended during the quota wait: %v", rig.store.statusList())
			default:
			}
			if status, _ := r.live(); status != SessionQueued {
				t.Errorf("status while it waits for quota = %s, want queued", status)
			}
			if len(rig.launcher.all()) != 0 {
				t.Error("a pod was launched while the quota refused")
			}

			ll.refuse.Store(false)
			waitDone(t, r)
			statuses := rig.store.statusList()
			if countOf(statuses, SessionFailed) != 0 || statuses[len(statuses)-1] != SessionStopped {
				t.Errorf("statuses = %v, want it to run and end stopped", statuses)
			}
			if !strings.Contains(strings.Join(statuses, ","), SessionQueued) {
				t.Errorf("statuses = %v, want queued stored for the wait", statuses)
			}
			rig.store.mu.Lock()
			notices := 0
			for _, e := range rig.store.events {
				if e.Kind == noticeEventKind && strings.Contains(string(e.Event), NoticeLaunchWaiting) {
					notices++
				}
			}
			rig.store.mu.Unlock()
			if notices != 1 {
				t.Errorf("%d launch_waiting notices, want exactly 1", notices)
			}
			if running, _ := rig.runner.slots.counts(uuidString(provider)); running != 0 {
				t.Errorf("running slots at the end = %d, want 0", running)
			}
		})
	}
}

// TestQuotaRefusedLaunchGivesTheSlotBack: while one session waits for quota
// the provider's slot goes to the next in line, so a launch that cannot get
// a pod never holds the line (and a parent waiting to take its slot back,
// whose pod is what the quota is full of, is never starved by it).
func TestQuotaRefusedLaunchGivesTheSlotBack(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	ll := newLineLauncher(rig)
	ll.refuse.Store(true)
	rig.runner.quotaBackoff, rig.runner.quotaBackoffMax = time.Millisecond, 3*time.Millisecond
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	a := rig.startSingle(t, "a", provider, &one)
	waitUntil(t, "a is refused", func() bool { _, n, _, _ := ll.snapshot(); return n >= 3 })
	// A stranger's turn asks for the slot: it is granted although a is first
	// in line, because a holds nothing between its attempts.
	other := rig.runner.slots.acquire(context.Background(), provider, &one)
	waitUntil(t, "the stranger is granted the slot while a waits", func() bool { return isReady(other) })
	other.release()
	ll.refuse.Store(false)
	waitDone(t, a)
}

// TestRestartRebuildsTheLineInOrder: the sessions a restart finds
// waiting are resumed in the order the store lists them, and whatever order
// their resumes finish in, each takes the place its oldest queued message's
// sent_at gives it, so the line comes out as the last server had it. More
// than the resume slots (4) are rebuilt while the provider is busy, because
// a resume that has to wait in line gives its resume slot back.
// Kills: ignoring the ticket key (the line is the order the resumes joined,
// reversed here) fails the order assertion; keeping the resume slot until
// Hello leaves only 4 of the 7 in line (assertion on waiting).
func TestRestartRebuildsTheLineInOrder(t *testing.T) {
	t.Parallel()
	const n = 7
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	ll := newLineLauncher(rig)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	key := uuidString(provider)
	hold := rig.runner.slots.acquire(context.Background(), provider, &one)
	<-hold.ready
	t.Cleanup(hold.release)
	base := time.Now().Add(-time.Hour)
	ids := make([]pgtype.UUID, n)
	rows := map[string]sqlc.Session{}
	stored := map[string][]sqlc.SessionMessage{}
	for i := range ids {
		ids[i], err = newUUID()
		if err != nil {
			t.Fatal(err)
		}
		at := pgtype.Timestamptz{Time: base.Add(time.Duration(i) * time.Minute), Valid: true}
		stored[uuidString(ids[i])] = []sqlc.SessionMessage{{SessionID: ids[i], N: 1, PromptID: "conv-" + uuidString(ids[i]) + "-1", Prompt: fmt.Sprintf("job %d", i), SentAt: at, Queued: true}}
		rows[uuidString(ids[i])] = sqlc.Session{ID: ids[i], ProjectID: rig.project, Status: SessionInterrupted, Generation: 1, SingleReply: true}
	}
	p := labPlan{
		cfg:      LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		provider: sqlc.Provider{ID: provider, Name: "p", ConcurrencyLimit: &one},
		env:      map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:   []byte(convSecret),
		harness:  LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
	}
	// The store lists them newest first, the reverse of the line, so a line
	// that kept the order of the resumes would come out backwards.
	rig.runner.mu.Lock()
	rig.runner.autoResume = func(id string) resumeOutcome {
		_, _, err := rig.runner.resumeSession(rows[id], p, "", nil, sessionResume{from: SessionInterrupted, messages: stored[id]})
		if err != nil {
			t.Errorf("resume %s: %v", id, err)
		}
		return resumeSettled
	}
	rig.runner.mu.Unlock()
	rig.store.mu.Lock()
	for i := n - 1; i >= 0; i-- {
		rig.store.queuedIDs = append(rig.store.queuedIDs, ids[i])
	}
	rig.store.mu.Unlock()
	// Start again, as a restart does: it lists the queued sessions.
	if err := rig.runner.Start(context.Background(), ll); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "every session is back in line", func() bool {
		_, w := rig.runner.slots.counts(key)
		return w == n
	})
	if got := len(rig.launcher.all()); got != 0 {
		t.Fatalf("%d pods launched while the line was rebuilt, want none", got)
	}
	hold.release()
	waitUntil(t, "all launched", func() bool { o, _, _, _ := ll.snapshot(); return len(o) == n })
	order, _, _, _ := ll.snapshot()
	for i := range ids {
		if order[i] != uuidString(ids[i]) {
			t.Fatalf("launch %d was %s, want %s (oldest message first): %v", i, order[i], uuidString(ids[i]), order)
		}
	}
}

// TestStopOfAWaitingSessionNeedsNoPod: a session waiting in line is stopped
// at once: it leaves the line, launches nothing, its message is never sent,
// and the one behind it moves up.
// Kills: a wait that does not select on the stop leaves the run in line
// (waitDone times out); dropping the stopped mapping in launchEnd ends it
// failed or interrupted (status assertion).
func TestStopOfAWaitingSessionNeedsNoPod(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	ll := newLineLauncher(rig)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	key := uuidString(provider)
	hold := rig.runner.slots.acquire(context.Background(), provider, &one)
	<-hold.ready
	t.Cleanup(hold.release)
	first := rig.startSingle(t, "first", provider, &one)
	second := rig.startSingle(t, "second", provider, &one)
	waitUntil(t, "both wait", func() bool { _, w := rig.runner.slots.counts(key); return w == 2 })
	if !first.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, first)
	if _, w := rig.runner.slots.counts(key); w != 1 {
		t.Errorf("waiting = %d after the stop, want only the second", w)
	}
	if got := len(rig.launcher.all()); got != 0 {
		t.Errorf("%d pods launched for a stopped session, want none", got)
	}
	rig.store.mu.Lock()
	statuses := rig.store.statusList2()
	unqueues := len(rig.store.unqueues)
	rig.store.mu.Unlock()
	if !strings.Contains(statuses[first.idStr], SessionStopped) {
		t.Errorf("the stopped session's statuses = %q, want it to end stopped", statuses[first.idStr])
	}
	if unqueues != 1 {
		t.Errorf("unqueue writes = %d, want 1: the message of a stopped session is never sent", unqueues)
	}
	hold.release()
	waitDone(t, second)
	order, _, _, _ := ll.snapshot()
	if len(order) != 1 || order[0] != second.idStr {
		t.Errorf("launched %v, want only the second", order)
	}
}

// statusList2 is the statuses written, per session. f.mu must be held.
func (f *fakeConvStore) statusList2() map[string]string {
	out := map[string]string{}
	for _, s := range f.statuses {
		out[uuidString(s.ID)] += s.Status + ","
	}
	return out
}

// TestServerStopLeavesAWaitingSessionResumable: a shutdown while a session
// waits in line ends it interrupted with its message still queued, single
// reply or not, so the next server rebuilds the line from it; nothing was
// launched, so nothing is lost.
// Kills: the old failed ending for a single-reply run (status assertion);
// unqueueing the message on the way out (unqueue assertion).
func TestServerStopLeavesAWaitingSessionResumable(t *testing.T) {
	t.Parallel()
	for _, single := range []bool{true, false} {
		t.Run(fmt.Sprintf("single reply %v", single), func(t *testing.T) {
			t.Parallel()
			one := int32(1)
			rig := newConvRig(t, &sessionPlan{})
			newLineLauncher(rig)
			// The runner's own resume path is not under test.
			rig.runner.mu.Lock()
			rig.runner.autoResume = func(string) resumeOutcome { return resumeSettled }
			rig.runner.mu.Unlock()
			provider, err := newUUID()
			if err != nil {
				t.Fatal(err)
			}
			hold := rig.runner.slots.acquire(context.Background(), provider, &one)
			<-hold.ready
			t.Cleanup(hold.release)
			var r *sessionRun
			if single {
				r = rig.startSingle(t, "waits", provider, &one)
			} else {
				r = rig.startOn(t, "waits", provider, &one)
			}
			waitUntil(t, "it waits", func() bool { return r.slotWaitingNow() })
			rig.cancel()
			waitDone(t, r)
			rig.store.mu.Lock()
			unqueues := len(rig.store.unqueues)
			rig.store.mu.Unlock()
			if got := strings.Join(rig.store.statusList(), ","); got != "running,queued,interrupted" {
				t.Errorf("statuses = %s, want running,queued,interrupted", got)
			}
			if unqueues != 0 {
				t.Errorf("%d unqueue writes, want none: the message is still to be sent", unqueues)
			}
			if s := rig.store.lastSummary(t); s.EndReason != SessionEndRollout {
				t.Errorf("end reason = %q, want %q so the relaunch keeps the permission mode", s.EndReason, SessionEndRollout)
			}
		})
	}
}

// TestMessageToAWaitingSessionIsAcceptedAtOnce: a follow-up sent to a
// session that waits in line is stored queued and answered at once, not
// when the pod finally launches, and goes with the first turn.
// Kills: a wait that does not serve the prompt channel blocks the send until
// the line moves (the bounded send times out, assertion).
func TestMessageToAWaitingSessionIsAcceptedAtOnce(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	newLineLauncher(rig)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	hold := rig.runner.slots.acquire(context.Background(), provider, &one)
	<-hold.ready
	t.Cleanup(hold.release)
	r := rig.startOn(t, "one", provider, &one)
	waitUntil(t, "it waits", func() bool { return r.slotWaitingNow() })
	ctx, cancel := context.WithTimeout(context.Background(), loadFactor*2*time.Second)
	defer cancel()
	p, err := r.sendPrompt(ctx, "two", "u1", nil)
	if err != nil || p.N != 2 || !p.Queued {
		t.Fatalf("send to a waiting session = %+v, %v; want message 2 queued", p, err)
	}
	waitUntil(t, "its statuses written", func() bool { return len(rig.store.statusList()) >= 2 })
	if running := countOf(rig.store.statusList(), SessionRunning); running != 1 {
		t.Errorf("running written %d times, want 1 (a message to a waiting run does not store running)", running)
	}
	hold.release()
	waitUntil(t, "both sent in order", func() bool {
		all := rig.launcher.all()
		return len(all) == 1 && len(sentIDs(all[0])) == 2
	})
	if ids := sentIDs(rig.launcher.all()[0]); ids[0] != promptID(r, 1) || ids[1] != promptID(r, 2) {
		t.Errorf("sent %v, want messages 1 and 2 in order", ids)
	}
}

// TestLaunchTicketsAreServedByAcceptTimeAfterPodHolders: the line's order is
// tickets by launchAt (a late joiner with an older key goes ahead), behind
// every waiter that holds a pod, and promote clears the ticket.
// Kills: appending a ticket instead of inserting it by key fails the
// "older key" step; inserting a pod holder after tickets fails the "pod
// holder" step.
func TestLaunchTicketsAreServedByAcceptTimeAfterPodHolders(t *testing.T) {
	t.Parallel()
	s := newProviderSlots()
	t0 := time.Now()
	holder := s.join("p", 1, true, time.Time{})
	late := s.join("p", 1, true, t0.Add(2*time.Second))
	early := s.join("p", 1, true, t0.Add(time.Second))
	tie := s.join("p", 1, true, t0.Add(time.Second))
	pod := s.join("p", 1, true, time.Time{})
	pod2 := s.join("p", 1, true, time.Time{})
	want := []*providerSlot{pod, pod2, early, tie, late}
	for i, w := range want {
		if got := w.lineIndex(); got != i {
			t.Errorf("waiter %d is at %d, want %d", i, got, i)
		}
	}
	if !late.promote() || late.lineIndex() != 0 {
		t.Fatalf("promote did not move the ticket to the front")
	}
	after := s.join("p", 1, true, t0)
	pod3 := s.join("p", 1, true, time.Time{})
	if late.lineIndex() != 0 || pod3.lineIndex() >= after.lineIndex() {
		t.Errorf("after promote: late at %d, pod holder at %d, ticket at %d; want the promoted one first and the pod holder ahead of the ticket", late.lineIndex(), pod3.lineIndex(), after.lineIndex())
	}
	holder.release()
	if !isReady(late) {
		t.Error("the promoted ticket was not granted when the slot freed")
	}

	// A promoted ticket is a waiter like the pod holders: a ticket that
	// joins later with an older key still goes behind it.
	s2 := newProviderSlots()
	h2 := s2.join("p", 1, true, time.Time{})
	a := s2.join("p", 1, true, t0.Add(time.Second))
	b := s2.join("p", 1, true, t0.Add(2*time.Second))
	if !b.promote() {
		t.Fatal("promote refused")
	}
	c := s2.join("p", 1, true, t0)
	if b.lineIndex() != 0 || c.lineIndex() != 1 || a.lineIndex() != 2 {
		t.Errorf("line after promoting b and joining an older ticket: b %d, c %d, a %d; want 0, 1, 2", b.lineIndex(), c.lineIndex(), a.lineIndex())
	}
	h2.release()
}

// TestRedirectOfAWaitingSessionIsAllowed: nothing runs for a session waiting
// in line, so a move to another provider is not refused as "harness starting".
// The end-to-end redirect is TestRedirectMovesTheSlotLine.
func TestRedirectOfAWaitingSessionIsAllowed(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	newLineLauncher(rig)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	hold := rig.runner.slots.acquire(context.Background(), provider, &one)
	<-hold.ready
	t.Cleanup(hold.release)
	r := rig.startOn(t, "waits", provider, &one)
	waitUntil(t, "it waits", func() bool { return r.slotWaitingNow() })
	if _, err := r.checkRedirectable(1); err != nil {
		t.Errorf("redirect of a waiting session: %v, want allowed", err)
	}
	r.mu.Lock()
	r.launchWaiting = false
	r.mu.Unlock()
	if _, err := r.checkRedirectable(1); !errors.Is(err, errHarnessStarting) {
		t.Errorf("redirect with the harness starting: %v, want %v", err, errHarnessStarting)
	}
}

// TestDispatchChildAtLimitOneRunsAheadOfTheLine: with concurrency_limit 1, a
// parent holding the only slot dispatches a child while three sessions wait
// in line with no pod. The parent yields its slot (which goes to the first
// in line: the child does not exist yet), the child asks without a ticket,
// its parent holding a pod and waiting on it, so it is served ahead of the
// two sessions still waiting, completes, and the parent takes its slot back
// ahead of the last one too, so the dispatch result arrives and nothing
// deadlocks. The sessions waiting behind then run in order.
// Kills: giving the child a ticket sorted by accept time launches the two
// other sessions before it (launch order assertion); a parent's re-acquire
// as a ticket lets the last session launch before the parent's result (the
// bounded wait for the result fails).
func TestDispatchChildAtLimitOneRunsAheadOfTheLine(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newDispatchRig(t)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.provider = sqlc.Provider{ID: provider, Name: "p", ConcurrencyLimit: &one}
	parent := rig.startOn(t, "parent task", provider, &one)
	rig.scriptFor(parent.idStr, rig.hang())
	rig.hello(t, parent)
	ps := rig.sessionOf(t, parent)
	var queued []*sessionRun
	for i := range 3 {
		r := rig.startSingle(t, fmt.Sprintf("queued %d", i), provider, &one)
		// Each turn stays open until the test completes it.
		rig.scriptFor(r.idStr, rig.hang())
		queued = append(queued, r)
	}
	key := uuidString(provider)
	waitUntil(t, "three sessions wait", func() bool { _, w := rig.runner.slots.counts(key); return w == 3 })
	launchedIs := func(want ...*sessionRun) {
		t.Helper()
		waitUntil(t, "the pods launched", func() bool { return len(rig.launcher.all()) == len(want) })
		for i, w := range want {
			if got := rig.launcher.all()[i].spec.SessionID; got != w.idStr {
				t.Fatalf("pod %d is for %s, want %s", i, got, w.idStr)
			}
		}
	}
	complete := func(r *sessionRun) {
		t.Helper()
		// Its turn has started, so the completion is for an open turn.
		waitUntil(t, "the turn started", func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return len(r.prompts) > 0 && r.prompts[0].turnID != ""
		})
		rig.sessionOf(t, r).send(agentEvent("main", rig.plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-" + promptID(r, 1), PromptId: promptID(r, 1), Success: true}))
	}

	sendDispatch(ps, "d1", "do the sub-task")
	// The slot the parent gave back goes to the first in line.
	launchedIs(parent, queued[0])
	waitUntil(t, "the child waits", func() bool { rig.mu.Lock(); defer rig.mu.Unlock(); return len(rig.children) == 1 })
	rig.mu.Lock()
	child := rig.children[0]
	rig.mu.Unlock()
	waitUntil(t, "the child waits in line", func() bool { _, w := rig.runner.slots.counts(key); return w == 3 })
	rig.scriptFor(child.idStr, rig.reply("child reply"))
	complete(queued[0])
	// The child is next, ahead of the two sessions that queued first; its
	// slot, given back when its turn completes, goes to the next of them
	// (the parent is not in line until the child's run has ended).
	waitUntil(t, "the child finishes", func() bool {
		select {
		case <-child.finished:
			return true
		default:
			return false
		}
	})
	// Its slot goes to the next session; the parent joins the line behind
	// that one but ahead of the last.
	launchedIs(parent, queued[0], child, queued[1])
	waitUntil(t, "the parent waits to take its slot back", func() bool { return parent.slotWait.Load() != nil && parent.slotWait.Load().lineIndex() == 0 })
	complete(queued[1])
	res := ps.waitResult(t, "d1")
	if !strings.HasPrefix(res.GetText(), "child reply") || res.GetError() != "" {
		t.Fatalf("dispatch result = %+v, want the child's reply", res)
	}
	if got := len(rig.launcher.all()); got != 4 {
		t.Fatalf("%d pods launched when the parent got its slot back, want 4: the last session waits for it", got)
	}
	ps.send(
		agentEvent("main", rig.plan.next(), &harnessv1.Message{Text: "all done"}),
		agentEvent("main", rig.plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-parent", PromptId: promptID(parent, 1), Success: true}),
	)
	launchedIs(parent, queued[0], child, queued[1], queued[2])
	complete(queued[2])
	waitAllDone(t, queued)
}

// TestQuotaRetryBacksOffAndDoubles: the retries of a refused launch are
// spaced by a backoff that doubles up to its maximum, so a full namespace is
// not asked a thousand times a second. Measured as the least time five gaps
// can take (10+20+40+80+160 ms), which load can only lengthen.
// Kills: a backoff that does not double (50 ms for the five gaps).
func TestQuotaRetryBacksOffAndDoubles(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	ll := newLineLauncher(rig)
	ll.refuse.Store(true)
	rig.runner.quotaBackoff, rig.runner.quotaBackoffMax = 10*time.Millisecond, 160*time.Millisecond
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	r := rig.startSingle(t, "work", provider, &one)
	waitUntil(t, "six attempts", func() bool { ll.mu.Lock(); defer ll.mu.Unlock(); return len(ll.times) >= 6 })
	ll.mu.Lock()
	span := ll.times[5].Sub(ll.times[0])
	ll.mu.Unlock()
	if span < 310*time.Millisecond {
		t.Errorf("six attempts took %v, want at least 310ms for a backoff that doubles from 10ms", span)
	}
	ll.refuse.Store(false)
	waitDone(t, r)
}

// TestRedirectRefusedOnceThePodIsBeingCreated: a redirect moves a session
// that waits, but not one whose pod is being created: from the grant on the
// harness is starting, as it is for any first launch.
// Kills: leaving the waiting flag set through the launch lets the redirect in.
func TestRedirectRefusedOnceThePodIsBeingCreated(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	ll := newLineLauncher(rig)
	ll.gate = make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(ll.gate) }) }
	t.Cleanup(open)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	r := rig.startOn(t, "work", provider, &one)
	waitUntil(t, "the launch is under way", func() bool {
		_, attempts, _, _ := ll.snapshot()
		return attempts >= 1 && r.slotWait.Load().isGranted()
	})
	if _, err := r.checkRedirectable(1); !errors.Is(err, errHarnessStarting) {
		t.Errorf("redirect while the pod is being created: %v, want %v", err, errHarnessStarting)
	}
	open()
	rig.hello(t, r)
}

// TestTicketLineIsNotStarvedByFollowUps: waiters that hold a pod are served
// ahead of the launch tickets, but after ticketEvery of them in a row while a
// ticket waits, the oldest ticket goes next, so a steady stream of follow-up
// turns delays the line and never stops it.
// Kills: dropping the skip count (the old grant order) never grants the
// ticket in 50 follow-ups (assertion); granting the youngest ticket instead
// of the oldest fails the second check.
func TestTicketLineIsNotStarvedByFollowUps(t *testing.T) {
	t.Parallel()
	s := newProviderSlots()
	t0 := time.Now()
	cur := s.join("p", 1, true, time.Time{})
	oldest := s.join("p", 1, true, t0)
	younger := s.join("p", 1, true, t0.Add(time.Second))
	grants := 0
	for i := 0; i < 50 && !isReady(oldest); i++ {
		next := s.join("p", 1, true, time.Time{}) // a follow-up turn, which holds a pod
		cur.release()
		grants++
		cur = next
		if !isReady(next) && !isReady(oldest) {
			t.Fatalf("grant %d went to nobody", grants)
		}
	}
	if !isReady(oldest) {
		t.Fatal("the oldest ticket was not granted in 50 follow-up grants")
	}
	if grants != ticketEvery+1 {
		t.Errorf("the ticket was granted at the %dth release, want the %dth (ticketEvery %d follow-ups first)", grants, ticketEvery+1, ticketEvery)
	}
	if isReady(younger) {
		t.Error("the younger ticket was granted with the oldest")
	}
}

// TestProviderLimitIsCachedAndEditsApplyAtOnce: a limit read through limitOf
// is kept for limitTTL, so many waiting sessions do not each read the
// database on every attempt; an edit (setLimit) applies at once, and with no
// TTL every ask reads.
// Kills: reading every time with a TTL set (call count assertion); not
// updating the cache in setLimit (the edited limit is not seen).
func TestProviderLimitIsCachedAndEditsApplyAtOnce(t *testing.T) {
	t.Parallel()
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	two, five := int32(2), int32(5)
	var calls atomic.Int32
	s := newProviderSlots()
	s.limitOf = func(context.Context, pgtype.UUID) (*int32, error) { calls.Add(1); return &two, nil }
	s.limitTTL = time.Hour
	for range 100 {
		s.acquire(context.Background(), provider, nil).release()
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("limit reads with a TTL = %d for 100 asks, want 1", got)
	}
	s.setLimit(provider, &five)
	if n, fresh := s.readLimit(context.Background(), provider, nil); n != 5 || !fresh || calls.Load() != 1 {
		t.Errorf("after an edit: limit %d (fresh %v), reads %d; want 5, true, 1", n, fresh, calls.Load())
	}
	s2 := newProviderSlots()
	s2.limitOf = func(context.Context, pgtype.UUID) (*int32, error) { calls.Add(1); return &two, nil }
	calls.Store(0)
	for range 10 {
		s2.acquire(context.Background(), provider, nil).release()
	}
	if got := calls.Load(); got != 10 {
		t.Errorf("limit reads with no TTL = %d for 10 asks, want 10", got)
	}
}

// TestQuotaWaitStoresStatusOnceAndKeepsOrder: sessions refused by the quota
// write queued once and running once the launch has succeeded, with no
// running/queued flips between; the refusal closes a gate so the line does
// not ask the cluster once per session per backoff; and the pods launch in
// the order the sessions were accepted.
// Kills: writing running at the grant and queued again at the refusal (the
// first design) gives running,queued,running,queued... (status assertion);
// no gate sends every session to the cluster each cycle (attempts bound);
// ignoring the ticket order when the gate opens fails the order assertion.
func TestQuotaWaitStoresStatusOnceAndKeepsOrder(t *testing.T) {
	t.Parallel()
	const n = 12
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	ll := newLineLauncher(rig)
	ll.refuse.Store(true)
	rig.runner.quotaBackoff, rig.runner.quotaBackoffMax = 15*time.Millisecond, 15*time.Millisecond
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	// The provider is held while they arrive, so each takes its place by
	// accept time before any is granted.
	hold := rig.runner.slots.acquire(context.Background(), provider, &one)
	<-hold.ready
	runs := make([]*sessionRun, n)
	for i := range runs {
		runs[i] = rig.startSingle(t, fmt.Sprintf("job %d", i), provider, &one)
	}
	waitUntil(t, "all in line", func() bool { _, w := rig.runner.slots.counts(uuidString(provider)); return w == n })
	hold.release()
	waitUntil(t, "two refusals", func() bool { _, a, _, _ := ll.snapshot(); return a >= 2 })
	time.Sleep(150 * time.Millisecond)
	_, attempts, _, _ := ll.snapshot()
	// About ten gate cycles, one attempt each, plus the sessions' first
	// tries; with no gate every session would ask every cycle (n * 10).
	if attempts > 40 {
		t.Errorf("%d launch attempts in about ten backoffs for %d sessions, want about one per backoff", attempts, n)
	}
	ll.refuse.Store(false)
	waitAllDone(t, runs)
	order, _, _, _ := ll.snapshot()
	for i, r := range runs {
		if order[i] != r.idStr {
			idx := map[string]int{}
			for k, rr := range runs {
				idx[rr.idStr] = k
			}
			got := []int{}
			for _, o := range order {
				got = append(got, idx[o])
			}
			t.Fatalf("launch %d was %s, want %s: the line keeps its order through a quota wait; launch order by accept index: %v", i, order[i], r.idStr, got)
		}
	}
	rig.store.mu.Lock()
	per := rig.store.statusList2()
	rig.store.mu.Unlock()
	for _, r := range runs {
		if got := per[r.idStr]; got != "running,queued,running,stopped," && got != "running,stopped," {
			t.Errorf("session %s wrote %q, want running,queued,running,stopped (or running,stopped for one never refused)", r.idStr[:8], got)
		}
	}
}

// TestUnsatisfiableQuotaFailsTheSession: a refusal that asks for more than
// the quota holds at all can never be met by waiting, so the session fails at
// once, visibly, with the reason, and the cluster is asked once.
// Kills: treating it as a wait leaves it queued for good (the bounded wait
// for the end times out).
func TestUnsatisfiableQuotaFailsTheSession(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	ll := newLineLauncher(rig)
	ll.refuseErr = errors.New(`kube: create pod x: pods "x" is forbidden: exceeded quota: harness, requested: pods=1,requests.memory=6Gi, used: pods=0,requests.memory=0, limited: pods=10,requests.memory=5Gi`)
	ll.refuse.Store(true)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	r := rig.startSingle(t, "too big", provider, &one)
	waitDone(t, r)
	if _, attempts, _, _ := ll.snapshot(); attempts != 1 {
		t.Errorf("%d launch attempts, want 1", attempts)
	}
	statuses := rig.store.statusList()
	if statuses[len(statuses)-1] != SessionFailed {
		t.Errorf("statuses = %v, want it to end failed", statuses)
	}
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	found := false
	for _, e := range rig.store.events {
		if e.Kind == noticeEventKind && strings.Contains(string(e.Event), NoticeLaunchFailed) && strings.Contains(string(e.Event), "waiting cannot help") {
			found = true
		}
	}
	if !found {
		t.Error("no launch_failed notice saying waiting cannot help")
	}
}

// TestQuotaWaitSaysWhyAgainEveryNoticeInterval: a session that keeps waiting
// for quota re-posts its launch_waiting notice every quotaNoticeEvery.
// Kills: no re-post leaves one notice (count assertion).
func TestQuotaWaitSaysWhyAgainEveryNoticeInterval(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	ll := newLineLauncher(rig)
	ll.refuse.Store(true)
	rig.runner.quotaBackoff, rig.runner.quotaBackoffMax = 50*time.Millisecond, 50*time.Millisecond
	rig.runner.quotaNoticeEvery = 30 * time.Millisecond
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	r := rig.startSingle(t, "waits", provider, &one)
	count := func() int {
		rig.store.mu.Lock()
		defer rig.store.mu.Unlock()
		n := 0
		for _, e := range rig.store.events {
			if e.Kind == noticeEventKind && strings.Contains(string(e.Event), NoticeLaunchWaiting) {
				n++
			}
		}
		return n
	}
	waitUntil(t, "three notices", func() bool { return count() >= 3 })
	ll.refuse.Store(false)
	waitDone(t, r)
}

// TestStopDuringLaunchEndsStopped: a stop that arrives while the launcher is
// being called (the pod is being created) cancels that call, and the session
// ends stopped, not failed with "context canceled". A launch that never
// answers is bounded by launchBound and gives the slot back.
// Kills: reporting the cancelled call's error as the launch's ends it failed
// (status assertion); no bound leaves the slot held (bounded wait).
func TestStopDuringLaunchEndsStopped(t *testing.T) {
	t.Parallel()
	t.Run("stop", func(t *testing.T) {
		t.Parallel()
		one := int32(1)
		rig := newConvRig(t, &sessionPlan{})
		ll := newLineLauncher(rig)
		ll.hang.Store(true)
		provider, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		r := rig.startSingle(t, "work", provider, &one)
		waitUntil(t, "the launch is under way", func() bool { _, a, _, _ := ll.snapshot(); return a >= 1 })
		if !r.requestStop() {
			t.Fatal("stop refused")
		}
		waitDone(t, r)
		statuses := rig.store.statusList()
		if statuses[len(statuses)-1] != SessionStopped || countOf(statuses, SessionFailed) != 0 {
			t.Errorf("statuses = %v, want it to end stopped", statuses)
		}
		if running, _ := rig.runner.slots.counts(uuidString(provider)); running != 0 {
			t.Errorf("running slots = %d, want 0", running)
		}
	})
	t.Run("a launch that never answers", func(t *testing.T) {
		t.Parallel()
		one := int32(1)
		rig := newConvRig(t, &sessionPlan{})
		ll := newLineLauncher(rig)
		ll.hang.Store(true)
		rig.runner.launchBound = 30 * time.Millisecond
		provider, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		r := rig.startSingle(t, "work", provider, &one)
		waitDone(t, r)
		statuses := rig.store.statusList()
		if statuses[len(statuses)-1] != SessionFailed {
			t.Errorf("statuses = %v, want it to end failed", statuses)
		}
		if running, _ := rig.runner.slots.counts(uuidString(provider)); running != 0 {
			t.Errorf("running slots = %d after the bound, want 0", running)
		}
	})
}

// TestChildQuotaExpiryLeavesTheGate: a dispatched child whose quota wait
// runs out leaves the gate, so no zombie waiter is left for the next opening
// to wait a second on.
// Kills: dropping the leave on expiry leaves a waiter (count assertion).
func TestChildQuotaExpiryLeavesTheGate(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	ll := newLineLauncher(rig)
	ll.refuse.Store(true)
	rig.runner.quotaBackoff, rig.runner.quotaBackoffMax = time.Hour, time.Hour
	rig.runner.childQuotaWait = 30 * time.Millisecond
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	one := int32(1)
	// The first run closes the gate; the child then waits at it.
	first := rig.startSingle(t, "first", provider, &one)
	waitUntil(t, "the gate is closed", func() bool { return rig.runner.quota.isClosed() })
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	p := labPlan{
		cfg:      LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		provider: sqlc.Provider{ID: provider, Name: "p", ConcurrencyLimit: &one},
		env:      map[string]string{"ANTHROPIC_API_KEY": convSecret},
		secret:   []byte(convSecret),
		harness:  LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node"}},
	}
	rig.runner.mu.Lock()
	rig.runner.active[first.idStr] = first
	rig.runner.mu.Unlock()
	child, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1, SingleReply: true,
		ParentSessionID: first.id, Depth: 1}, p, "sub", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, child)
	g := &rig.runner.quota
	g.mu.Lock()
	n := len(g.waiters)
	g.mu.Unlock()
	if n != 1 { // the first run only
		t.Errorf("%d waiters at the gate after the child expired, want 1 (the first run)", n)
	}
	start := time.Now()
	ll.refuse.Store(false)
	g.open()
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Errorf("opening the gate took %v: a waiter that left was waited for", d)
	}
	waitDone(t, first)
}
