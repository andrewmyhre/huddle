package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests cover the message queue (IMM-2017): a message sent while a
// turn is in flight is accepted, queued and sent after it, in order, and a
// provider's concurrency limit bounds the turns open at once across
// sessions.
//
// The harness is turnRecorder, which records every turn's start and end
// and notes a violation the moment a prompt arrives while a turn it should
// not overlap is open. So an overlap is observed when it happens rather
// than polled for afterwards, and a test can assert that none happened.

// turnRecorder is a fake harness (an onPrompt for fakeLabLauncher). Each
// prompt starts a turn; hold says whether the turn stays open until the
// test calls complete, otherwise it completes at once.
type turnRecorder struct {
	seq atomic.Uint64

	mu   sync.Mutex
	hold func(promptID string) bool
	// across says a turn open in any session is an overlap, not only one
	// in the same session.
	across     bool
	open       map[*fakeLabSession]string
	log        []string
	violations []string
	maxOpen    int
}

func newTurnRecorder(across bool, hold func(string) bool) *turnRecorder {
	return &turnRecorder{across: across, hold: hold, open: map[*fakeLabSession]string{}}
}

func (rec *turnRecorder) onPrompt(s *fakeLabSession, promptID string) {
	rec.mu.Lock()
	for other, id := range rec.open {
		if other == s || rec.across {
			rec.violations = append(rec.violations, fmt.Sprintf("%s started while %s was open", promptID, id))
		}
	}
	rec.open[s] = promptID
	rec.maxOpen = max(rec.maxOpen, len(rec.open))
	rec.log = append(rec.log, "start "+promptID)
	hold := rec.hold != nil && rec.hold(promptID)
	rec.mu.Unlock()
	s.send(agentEvent("main", rec.seq.Add(1), &harnessv1.TurnStarted{TurnId: "turn-" + promptID, PromptId: promptID}))
	if !hold {
		rec.complete(s)
	}
}

// complete ends s's open turn. The turn is marked closed before the
// TurnCompleted goes, so the runner can only learn of it afterwards: a
// prompt the runner sends once it has seen the completion is never
// mistaken for an overlap.
func (rec *turnRecorder) complete(s *fakeLabSession) {
	rec.mu.Lock()
	id, ok := rec.open[s]
	delete(rec.open, s)
	if ok {
		rec.log = append(rec.log, "end "+id)
	}
	rec.mu.Unlock()
	if !ok {
		panic("turnRecorder: no open turn to complete")
	}
	s.send(
		agentEvent("main", rec.seq.Add(1), &harnessv1.Message{Text: "answer to " + id}),
		agentEvent("main", rec.seq.Add(1), &harnessv1.TurnCompleted{TurnId: "turn-" + id, PromptId: id, Success: true}),
	)
}

func (rec *turnRecorder) snapshot() (log, violations []string, open, maxOpen int) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return append([]string(nil), rec.log...), append([]string(nil), rec.violations...), len(rec.open), rec.maxOpen
}

// openSession is the session with an open turn, when exactly one has.
func (rec *turnRecorder) openSession() *fakeLabSession {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.open) != 1 {
		return nil
	}
	for s := range rec.open {
		return s
	}
	return nil
}

// startOn starts a session on provider, whose concurrency limit at
// launch is limit (nil: none).
func (rig *convRig) startOn(t *testing.T, first string, provider pgtype.UUID, limit *int32) *sessionRun {
	t.Helper()
	return rig.startProvider(t, first, sqlc.Provider{ID: provider, Name: "p", ConcurrencyLimit: limit})
}

// startProvider starts a session whose first message is first on
// provider, as stored when it launches.
func (rig *convRig) startProvider(t *testing.T, first string, provider sqlc.Provider) *sessionRun {
	t.Helper()
	return rig.startScrubbing(t, first, provider, convSecret)
}

// startScrubbing is startProvider with secret as the credential the run
// scrubs from everything it stores and logs.
func (rig *convRig) startScrubbing(t *testing.T, first string, provider sqlc.Provider, secret string) *sessionRun {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	p := labPlan{
		cfg:      LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		provider: provider,
		env:      map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:   []byte(secret),
		harness:  LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
	}
	r, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1}, p, first, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func promptID(r *sessionRun, n int) string { return fmt.Sprintf("conv-%s-%d", r.idStr, n) }

// TestSessionQueuesMessagesSentMidTurn: two messages sent while the
// first turn is open are accepted at once with the next numbers and go to
// the harness at once (IMM-2209), queued until the agent takes each in.
// The harness runs them as turns of their own, in the order they arrived;
// the session stays running throughout and goes idle once, after the
// last.
func TestSessionQueuesMessagesSentMidTurn(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(id string) bool { return !strings.HasSuffix(id, "-3") })
	h.install(rig.launcher)
	r := rig.start(t, "one")
	rig.waitTurnStarted(t)

	for i, text := range []string{"two", "three"} {
		p, err := r.sendPrompt(context.Background(), text, "u1", nil)
		if err != nil {
			t.Fatalf("send %q mid-turn: %v", text, err)
		}
		if p.N != i+2 || p.PromptID != promptID(r, i+2) || !p.Queued || p.TurnID != "" {
			t.Errorf("send %q mid-turn = %+v queued %v, want n %d, queued", text, p, p.Queued, i+2)
		}
	}
	if status, _ := r.live(); status != SessionRunning {
		t.Errorf("live status with messages queued = %s, want running", status)
	}
	// sendPrompt answers after the run has tried to send the message.
	s := rig.launcher.all()[0]
	want := []string{promptID(r, 1) + "|one", promptID(r, 2) + "|two", promptID(r, 3) + "|three"}
	if got := s.promptList(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("prompts sent mid-turn = %v, want all three in order", got)
	}

	h.complete(s)
	rig.sentinel(t, s)
	if status, _ := r.live(); status != SessionRunning {
		t.Errorf("status with message 2's turn open = %s, want running", status)
	}
	if m2, m3 := liveMessage(t, r, 2), liveMessage(t, r, 3); m2.Queued || m2.CompletedAt != nil || !m3.Queued {
		t.Errorf("after turn 1: message 2 queued %v completed %v, message 3 queued %v; want 2 running, 3 queued", m2.Queued, m2.CompletedAt, m3.Queued)
	}
	h.complete(s)
	rig.waitCompleted(t, 3)
	turns := map[string]bool{}
	for _, m := range r.liveMessages() {
		if m.Queued || m.CompletedAt == nil || m.ConsumedAt == nil {
			t.Errorf("message %d after every turn: queued %v completed %v consumed %v", m.N, m.Queued, m.CompletedAt, m.ConsumedAt)
		}
		turns[m.TurnID] = true
	}
	if len(turns) != 3 {
		t.Errorf("turn ids = %v, want three", turns)
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionIdle, SessionStopped)
	st := rig.store
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.inserts) != 3 || st.inserts[1].Prompt != "two" || st.inserts[2].Prompt != "three" {
		t.Errorf("messages stored = %+v", st.inserts)
	}
}

// TestSessionTurnStartIsStoredThroughPostgres: against the real
// queries, a message's turn id is stored when its turn starts, before (and
// without) it completing, and its consumed_at when the agent takes it in;
// a queued message the agent never took in keeps no turn once the
// session is stopped, and is no longer queued. A session that can
// resume with a queued message is listed for an automatic resume until it
// is unqueued (IMM-2209).
func TestSessionTurnStartIsStoredThroughPostgres(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testDBPool(t)
	q := sqlc.New(pool)
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		VALUES ($1, 'conv-start', 'Conv', 'u1', false, $2)`, project, db.DefaultOrganization()); err != nil {
		t.Fatalf("insert project: %v", err)
	}
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	h := newSerialHarness(func(string) bool { return true })
	launcher := &fakeLabLauncher{}
	h.install(launcher)
	runner := newSessionRunner(q, nil)
	runner.flushEvery = 5 * time.Millisecond
	base, cancel := context.WithCancel(ctx)
	defer func() { cancel(); runner.Wait() }()
	if err := runner.Start(base, launcher); err != nil {
		t.Fatal(err)
	}
	row, err := q.CreateSession(ctx, sqlc.CreateSessionParams{
		ID: id, ProjectID: project, CreatedBy: "u1", HarnessKind: LabHarnessClaude,
		ProviderName: "p", Model: "claude-test", Status: SessionRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	r, err := runner.startSession(row, labPlan{
		cfg: LabConfig{Harness: LabHarnessClaude}, env: map[string]string{"ANTHROPIC_API_KEY": convSecret},
		secret: []byte(convSecret), harness: LabHarness{Image: "registry.invalid/harness:1"},
	}, "one", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "message 1's turn id stored", func() bool {
		ms, err := q.ListSessionMessages(ctx, id)
		return err == nil && len(ms) == 1 && ms[0].TurnID == "uuid-1" && ms[0].ConsumedAt.Valid && !ms[0].Queued
	})
	if _, err := r.sendPrompt(ctx, "two", "u1", nil); err != nil {
		t.Fatal(err)
	}
	r.requestStop()
	waitDone(t, r)
	ms, err := q.ListSessionMessages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 || ms[0].TurnID != "uuid-1" || ms[1].TurnID != "" || ms[1].Queued || ms[1].ConsumedAt.Valid {
		t.Errorf("stored messages = %+v, want message 1 started (uuid-1) and message 2 with no turn, not queued", ms)
	}
	// consumed_at is stored once, and only at the run's generation.
	at := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	if n, err := q.ConsumeSessionMessage(ctx, sqlc.ConsumeSessionMessageParams{SessionID: id, Generation: row.Generation, N: 1, ConsumedAt: at}); err != nil || n != 0 {
		t.Errorf("re-consume = %d, %v; want 0 rows", n, err)
	}
	if n, err := q.ConsumeSessionMessage(ctx, sqlc.ConsumeSessionMessageParams{SessionID: id, Generation: row.Generation + 1, N: 2, ConsumedAt: at}); err != nil || n != 0 {
		t.Errorf("consume at another generation = %d, %v; want 0 rows", n, err)
	}
	listed := func() bool {
		ids, err := q.ListSessionsWithQueuedMessages(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range ids {
			if c == id {
				return true
			}
		}
		return false
	}
	// A queued message on a stopped session is never listed; on one
	// that can resume, it is, until it is unqueued or taken in.
	if n, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{SessionID: id, Generation: row.Generation, N: 3, PromptID: "conv-x-3", Prompt: "three", SentAt: at, CreatedBy: "u1"}); err != nil || n != 1 {
		t.Fatalf("insert = %d, %v", n, err)
	}
	if listed() {
		t.Error("a stopped session is listed for a resume")
	}
	if _, err := q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: id, Generation: row.Generation, Status: SessionIdle}); err != nil {
		t.Fatal(err)
	}
	if !listed() {
		t.Error("an idle session with a queued message is not listed")
	}
	// A single-reply session is never resumed (IMM-2222), so never
	// listed, whatever it left queued.
	if _, err := pool.Exec(ctx, `UPDATE sessions SET single_reply = true WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if listed() {
		t.Error("a single-reply session is listed for a resume")
	}
	if _, err := pool.Exec(ctx, `UPDATE sessions SET single_reply = false WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if !listed() {
		t.Error("the session is not listed again once it is not single-reply")
	}
	if n, err := q.UnqueueSessionMessages(ctx, sqlc.UnqueueSessionMessagesParams{SessionID: id, Generation: row.Generation + 1}); err != nil || n != 0 {
		t.Errorf("unqueue at another generation = %d, %v; want 0 rows", n, err)
	}
	if n, err := q.UnqueueSessionMessages(ctx, sqlc.UnqueueSessionMessagesParams{SessionID: id, Generation: row.Generation}); err != nil || n != 1 {
		t.Errorf("unqueue = %d, %v; want 1 row", n, err)
	}
	if listed() {
		t.Error("listed after its messages were unqueued")
	}
	// Only an empty turn id is set, and only at the run's generation.
	if n, err := q.StartSessionMessage(ctx, sqlc.StartSessionMessageParams{SessionID: id, Generation: row.Generation, N: 1, TurnID: "other"}); err != nil || n != 0 {
		t.Errorf("re-start of a started message = %d, %v; want 0 rows", n, err)
	}
	if n, err := q.StartSessionMessage(ctx, sqlc.StartSessionMessageParams{SessionID: id, Generation: row.Generation + 1, N: 2, TurnID: "stale"}); err != nil || n != 0 {
		t.Errorf("start at another generation = %d, %v; want 0 rows", n, err)
	}
}

// TestSessionProviderLimitOneNeverOverlaps: two sessions on a
// provider with a concurrency limit of 1 never have turns open at once;
// the second waits, running with its message queued, and goes once the
// first turn completes. With no limit the same two overlap, which is the
// recorder's positive control: it can see an overlap when there is one.
func TestSessionProviderLimitOneNeverOverlaps(t *testing.T) {
	t.Parallel()
	one := int32(1)
	for _, tc := range []struct {
		name    string
		launch  *int32
		limitOf func(context.Context, pgtype.UUID) (*int32, error)
	}{
		{name: "limit at launch", launch: &one},
		// A limit set since launch applies from the next turn.
		{name: "limit read per turn", limitOf: func(context.Context, pgtype.UUID) (*int32, error) { return &one, nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newConvRig(t, &sessionPlan{})
			rig.runner.slots.limitOf = tc.limitOf
			rec := newTurnRecorder(true, func(string) bool { return true })
			rig.launcher.onPrompt = rec.onPrompt
			provider, err := newUUID()
			if err != nil {
				t.Fatal(err)
			}
			key := uuidString(provider)
			a := rig.startOn(t, "a", provider, tc.launch)
			b := rig.startOn(t, "b", provider, tc.launch)

			// Both have said Hello and asked for a slot, or one overlapped.
			// The slot counter moves before the granted turn's prompt reaches
			// the harness, so the recorder must also show that turn open;
			// reading it in that gap saw "open turns 0" on a loaded runner.
			waitUntil(t, "one turn running and one waiting", func() bool {
				_, v, open, _ := rec.snapshot()
				running, waiting := rig.runner.slots.counts(key)
				return len(v) > 0 || (running == 1 && waiting == 1 && open == 1)
			})
			if _, v, open, _ := rec.snapshot(); len(v) != 0 || open != 1 {
				t.Fatalf("with a limit of 1: open turns %d, overlaps %v", open, v)
			}
			// Exactly one of them waits: running, its message queued. The slot
			// counter moves before the run marks its message queued, so wait
			// for the mark (under load the test read the gap).
			waitUntil(t, "the waiting turn's message is marked queued", func() bool {
				n := 0
				for _, r := range []*sessionRun{a, b} {
					if m := r.liveMessages(); len(m) == 1 && m[0].Queued {
						n++
					}
				}
				return n == 1
			})
			queued := 0
			for _, r := range []*sessionRun{a, b} {
				// The one without a slot reads queued, the other running.
				status, _ := r.live()
				if want := map[bool]string{true: SessionQueued, false: SessionRunning}[len(r.liveMessages()) == 1 && r.liveMessages()[0].Queued]; status != want {
					t.Errorf("status = %s, want %s", status, want)
				}
				if m := r.liveMessages(); len(m) == 1 && m[0].Queued {
					queued++
				}
			}
			if queued != 1 {
				t.Errorf("sessions with their message queued = %d, want 1", queued)
			}

			first := rec.openSession()
			rec.complete(first)
			// Once the first run has handled its completion, the slot is
			// the other's: granted at once, nobody waiting.
			rig.sentinel(t, first)
			if running, waiting := rig.runner.slots.counts(key); running != 1 || waiting != 0 {
				t.Fatalf("slots after the first turn: %d running, %d waiting; want the waiter granted", running, waiting)
			}
			waitUntil(t, "the second turn", func() bool { l, _, _, _ := rec.snapshot(); return len(l) == 3 })
			rec.complete(rec.openSession())
			rig.waitCompleted(t, 2)

			log, v, _, maxOpen := rec.snapshot()
			if len(v) != 0 || maxOpen != 1 {
				t.Errorf("overlaps %v, most open at once %d, want none and 1", v, maxOpen)
			}
			if len(log) != 4 || !strings.HasPrefix(log[1], "end ") || !strings.HasPrefix(log[2], "start ") {
				t.Errorf("turns = %v, want one ending before the other starts", log)
			}
			if running, waiting := rig.runner.slots.counts(key); running != 0 || waiting != 0 {
				t.Errorf("slots after both turns: %d running, %d waiting; want none", running, waiting)
			}
		})
	}

	t.Run("no limit overlaps", func(t *testing.T) {
		rig := newConvRig(t, &sessionPlan{})
		rec := newTurnRecorder(true, func(string) bool { return true })
		rig.launcher.onPrompt = rec.onPrompt
		provider, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		rig.startOn(t, "a", provider, nil)
		rig.startOn(t, "b", provider, nil)
		waitUntil(t, "both turns open", func() bool { _, _, open, _ := rec.snapshot(); return open == 2 })
		if _, v, _, _ := rec.snapshot(); len(v) != 1 {
			t.Errorf("overlaps recorded = %v, want exactly one", v)
		}
		for _, s := range rig.launcher.all() {
			rec.complete(s)
		}
		rig.waitCompleted(t, 2)
	})
}

// TestSessionProviderLimitTwo: a limit of 2 lets two turns run at
// once and holds the third until one completes.
func TestSessionProviderLimitTwo(t *testing.T) {
	t.Parallel()
	two := int32(2)
	rig := newConvRig(t, &sessionPlan{})
	rec := newTurnRecorder(false, func(string) bool { return true })
	rig.launcher.onPrompt = rec.onPrompt
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	key := uuidString(provider)
	for _, first := range []string{"a", "b", "c"} {
		rig.startOn(t, first, provider, &two)
	}
	waitUntil(t, "two running and one waiting", func() bool {
		_, _, open, _ := rec.snapshot()
		running, waiting := rig.runner.slots.counts(key)
		return open > 2 || (open == 2 && running == 2 && waiting == 1)
	})
	if _, _, open, _ := rec.snapshot(); open != 2 {
		t.Fatalf("open turns = %d, want 2", open)
	}
	var s *fakeLabSession
	for _, ss := range rig.launcher.all() {
		if len(ss.promptList()) == 1 {
			s = ss
			break
		}
	}
	rec.complete(s)
	waitUntil(t, "the third turn", func() bool { l, _, _, _ := rec.snapshot(); return len(l) == 4 })
	if _, _, open, maxOpen := rec.snapshot(); open != 2 || maxOpen != 2 {
		t.Errorf("open %d, most open at once %d; want 2 and 2", open, maxOpen)
	}
	for _, ss := range rig.launcher.all() {
		if len(ss.promptList()) == 1 && rec.isOpen(ss) {
			rec.complete(ss)
		}
	}
	rig.waitCompleted(t, 3)
}

func (rec *turnRecorder) isOpen(s *fakeLabSession) bool {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	_, ok := rec.open[s]
	return ok
}

// TestProviderSlots: grants are first come first served under the limit,
// a waiter that leaves gives its place up, a raised limit grants at once,
// and lines are independent per provider.
func TestProviderSlots(t *testing.T) {
	t.Parallel()
	granted := func(p *providerSlot) bool {
		select {
		case <-p.ready:
			return true
		default:
			return false
		}
	}
	s := newProviderSlots()
	a, b, c := s.join("p", 1, true, time.Time{}), s.join("p", 1, true, time.Time{}), s.join("p", 1, true, time.Time{})
	other := s.join("q", 1, true, time.Time{})
	if !granted(a) || granted(b) || granted(c) || !granted(other) {
		t.Fatalf("granted a %v b %v c %v other %v; want a and other", granted(a), granted(b), granted(c), granted(other))
	}
	b.release() // leaves the line before its turn
	a.release()
	if !granted(c) || granted(b) {
		t.Errorf("after a: b %v c %v; want c", granted(b), granted(c))
	}
	a.release() // a second release changes nothing
	if running, waiting := s.counts("p"); running != 1 || waiting != 0 {
		t.Errorf("p: %d running %d waiting; want 1 and 0", running, waiting)
	}
	d, e := s.join("p", 1, true, time.Time{}), s.join("p", 1, true, time.Time{})
	if granted(d) || granted(e) {
		t.Fatal("granted past the limit")
	}
	// The limit raised to 3 with c still running: d and e go, in order,
	// and f waits.
	f := s.join("p", 3, true, time.Time{})
	if !granted(d) || !granted(e) || granted(f) {
		t.Errorf("after raising the limit: d %v e %v f %v; want d and e", granted(d), granted(e), granted(f))
	}
	g := s.join("p", 0, true, time.Time{}) // unlimited: f, then g
	if !granted(f) || !granted(g) {
		t.Errorf("unlimited: f %v g %v; want both", granted(f), granted(g))
	}
	for _, p := range []*providerSlot{c, d, e, f, g, other} {
		p.release()
	}
	if len(s.lines) != 0 {
		t.Errorf("lines left: %v", s.lines)
	}
}

// sentinel sends s a heartbeat and waits until the run has stored it: the
// run handles events in order, so by then it has acted on every event s
// sent before it.
func (rig *convRig) sentinel(t *testing.T, s *fakeLabSession) {
	t.Helper()
	count := func() int {
		rig.store.mu.Lock()
		defer rig.store.mu.Unlock()
		n := 0
		for _, e := range rig.store.events {
			if e.Kind == "heartbeat" {
				n++
			}
		}
		return n
	}
	before := count()
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Heartbeat{Heartbeat: &harnessv1.Heartbeat{}}})
	waitUntil(t, "the sentinel stored", func() bool { return count() > before })
}

// TestSessionOnlyWaitingIsBetweenTurns: a session whose message
// only waits for a provider slot has no turn open, so its harness ending
// cleanly, or going silent (IMM-2201), leaves it idle (resumable) rather
// than failed. The message stays queued (IMM-2209), and the session
// is resumed on its own to send it once the run has ended. Two runners
// share one set of slots at a limit of 1; A holds the only slot.
func TestSessionOnlyWaitingIsBetweenTurns(t *testing.T) {
	t.Parallel()
	one := int32(1)
	for _, ending := range []string{"lost", "harness ends"} {
		t.Run(ending, func(t *testing.T) {
			a := newConvRig(t, &sessionPlan{})
			recA := newTurnRecorder(true, func(string) bool { return true })
			a.launcher.onPrompt = recA.onPrompt
			b := newConvRig(t, &sessionPlan{})
			b.runner.slots = a.runner.slots
			if ending == "lost" {
				b.runner.lostTimeout, b.runner.lostCheck = 50*time.Millisecond, 10*time.Millisecond
			}
			resumed := make(chan string, 1)
			b.runner.mu.Lock()
			b.runner.autoResume = func(id string) resumeOutcome { resumed <- id; return resumeSettled }
			b.runner.mu.Unlock()
			provider, err := newUUID()
			if err != nil {
				t.Fatal(err)
			}
			key := uuidString(provider)
			// B's first turn runs and completes while the provider is free,
			// so its harness is up and idle when A takes the slot (a first
			// launch waits for the slot before it has a harness, IMM-2438;
			// it is a later turn that waits with one).
			rb := b.startOn(t, "b", provider, &one)
			b.waitCompleted(t, 1)
			waitUntil(t, "B's turn's slot is given back", func() bool { r, _ := a.runner.slots.counts(key); return r == 0 })
			a.startOn(t, "a", provider, &one)
			waitUntil(t, "A's turn", func() bool { _, _, open, _ := recA.snapshot(); return open == 1 })
			if _, err := rb.sendPrompt(context.Background(), "b2", "u1", nil); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "B waiting", func() bool { _, w := a.runner.slots.counts(key); return w == 1 })
			switch ending {
			case "harness ends":
				b.launcher.all()[0].end(nil)
			case "lost":
				b.launcher.all()[0].goSilent(time.Now().Add(-time.Second))
			}
			waitDone(t, rb)
			b.assertStatuses(t, SessionRunning, SessionIdle, SessionRunning, SessionQueued, SessionIdle)
			if got := b.launcher.all()[0].promptList(); len(got) != 1 {
				t.Errorf("B's prompts = %v, want only the first sent", got)
			}
			s := b.store.lastSummary(t)
			// The message is kept either way; going silent is noted.
			switch {
			case ending == "harness ends" && s.ErrorCount != 0:
				t.Errorf("B's errors = %v, want none: the message is kept", s.Errors)
			case ending == "lost" && (s.ErrorCount != 1 || !strings.Contains(s.Errors[0], "stopped responding")):
				t.Errorf("B's errors = %v, want only the lost harness noted", s.Errors)
			}
			if m := liveMessage(t, rb, 2); !m.Queued || m.CompletedAt != nil {
				t.Errorf("B's message = %+v, want still queued", m)
			}
			if !strings.Contains(b.logs.String(), "resuming it to send them") {
				t.Error("B's run did not ask to be resumed")
			}
			select {
			case id := <-resumed:
				if id != rb.idStr {
					t.Errorf("resumed %s, want B", id)
				}
			case <-time.After(loadFactor * 5 * time.Second):
				t.Error("B was not resumed to send its queued message")
			}
			if ending == "lost" && s.EndReason != SessionEndLost {
				t.Errorf("B's end reason = %q, want %q", s.EndReason, SessionEndLost)
			}
			if running, waiting := a.runner.slots.counts(key); running != 1 || waiting != 0 {
				t.Errorf("slots after B ended: %d running, %d waiting; want A's only", running, waiting)
			}
		})
	}
}

// TestSessionMidTurnHarnessDeathStillFails: the B1 fix keeps a turn
// that is really open counting as mid-turn, with a message queued behind it.
func TestSessionMidTurnHarnessDeathStillFails(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	if p, err := r.sendPrompt(context.Background(), "later", "u1", nil); err != nil || !p.Queued {
		t.Fatalf("send mid-turn = %+v, %v; want it queued", p, err)
	}
	rig.launcher.all()[0].end(nil)
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionFailed)
}

// TestSessionAPIMessageDuringAResumeQueues (S2): a message arriving
// while another request is resuming the session waits for the resume
// and queues behind its message (202), rather than answering 409.
func TestSessionAPIMessageDuringAResumeQueues(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{2: true}})
	c := rig.create(t, "first")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)

	gate := make(chan struct{})
	rig.launcher.mu.Lock()
	rig.launcher.liveGate = gate
	rig.launcher.mu.Unlock()
	type answer struct {
		code int
		body string
	}
	resumed, second := make(chan answer, 1), make(chan answer, 1)
	go func() {
		rec := rig.send(t, c.ID, "resume")
		resumed <- answer{rec.Code, rec.Body.String()}
	}()
	waitUntil(t, "the resume part way", func() bool { return rig.api.runner.resumingC(c.ID) != nil })
	waiting := make(chan struct{}, 1)
	rig.api.resumeWait = func() { waiting <- struct{}{} }
	go func() {
		rec := rig.send(t, c.ID, "meanwhile")
		second <- answer{rec.Code, rec.Body.String()}
	}()
	// The second request either starts waiting for the resume or answers;
	// the resume cannot finish until the gate opens, so an answer now is a
	// refusal.
	select {
	case <-waiting:
	case a := <-second:
		t.Fatalf("message during the resume answered before it ended: %d %s", a.code, a.body)
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the message during the resume neither waited nor answered")
	}
	close(gate)
	for name, ch := range map[string]chan answer{"resume": resumed, "meanwhile": second} {
		select {
		case a := <-ch:
			if a.code != http.StatusAccepted {
				t.Errorf("%s = %d %s, want 202", name, a.code, a.body)
			}
		case <-time.After(loadFactor * 5 * time.Second):
			t.Fatalf("%s not answered", name)
		}
	}
	msgs := rig.get(t, c.ID).Body.Messages
	if len(msgs) != 3 || msgs[1].Message != "resume" || msgs[2].Message != "meanwhile" {
		t.Errorf("messages = %+v, want the resume's then the queued one", msgs)
	}
	// Both went to the resumed harness, in that order (IMM-2209). The 202s
	// do not wait for the harness to receive them, so wait for delivery.
	waitUntil(t, "both prompts delivered to the resumed harness", func() bool {
		return len(rig.launcher.all()[1].promptList()) >= 2
	})
	if got := rig.launcher.all()[1].promptList(); len(got) != 2 || !strings.HasSuffix(got[0], "|resume") || !strings.HasSuffix(got[1], "|meanwhile") {
		t.Errorf("resumed prompts = %v, want the resume's then the other", got)
	}
}
