package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// One live harness per session (IMM-2129). The SQL fences themselves
// are pinned against Postgres in db/conversation_generation_test.go; these
// pin the runner and the API around them.

// lateHello is an event an old harness sends after a newer launch has
// taken its session over; nothing of it may be stored.
func lateHello() *harnessv1.FromHarness {
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Hello{Hello: &harnessv1.Hello{HarnessId: "late-old-harness", HarnessKind: LabHarnessClaude, HarnessVersion: "1"}}}
}

// TestSessionSupersededRunStopsItsHarness: once another launch has
// claimed the session (its generation moved on), the run's next write
// is refused, and the run then stops its harness and writes nothing more,
// its final status included.
func TestSessionSupersededRunStopsItsHarness(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	r := rig.start(t, "one")
	rig.waitCompleted(t, 1)
	waitUntil(t, "status idle", func() bool {
		got := rig.store.statusList()
		return len(got) > 0 && got[len(got)-1] == SessionIdle
	})
	rig.store.mu.Lock()
	events, statuses := len(rig.store.events), len(rig.store.statuses)
	rig.store.mu.Unlock()

	rig.store.claim() // another launch claims it: generation 2
	sess := rig.launcher.all()[0]
	sess.send(lateHello())

	select {
	case <-r.finished:
	case <-time.After(loadFactor * 3 * time.Second):
		t.Fatal("the superseded run did not stop its harness and finish")
	}
	if n := sess.stopCount(); n < 1 {
		t.Errorf("harness stops = %d, want the superseded run to stop it", n)
	}
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	if len(rig.store.events) != events || len(rig.store.statuses) != statuses {
		t.Errorf("after the claim: %d events and %d statuses stored, want %d and %d (nothing more)",
			len(rig.store.events), len(rig.store.statuses), events, statuses)
	}
	if rig.store.refused == 0 {
		t.Error("no write was refused; the run never wrote at its stale generation")
	}
	if !strings.Contains(rig.logs.String(), "superseded by a newer launch") {
		t.Error("the run did not log that it was superseded")
	}
}

// TestSessionAPIResumeRefusedWhileAHarnessIsLive: a message to an idle
// session is refused with 409 while the driver still lists a harness
// launched for it that this server does not drive (a pod whose delete
// failed, or an old API's), and with 503 when the listing fails. Either
// way nothing is launched and the row goes back as it was, generation
// included. Once that harness is gone the message resumes it.
func TestSessionAPIResumeRefusedWhileAHarnessIsLive(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "one")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	var id pgtype.UUID
	_ = id.Scan(c.ID)
	row := func() sqlc.Session {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		return rig.db.convs[id]
	}
	before := row()

	// An orphan harness of the session, still running.
	orphan := &fakeLabSession{events: make(chan *harnessv1.FromHarness, 1), done: make(chan struct{})}
	orphan.spec.SessionID = c.ID
	rig.launcher.mu.Lock()
	rig.launcher.sessions = append(rig.launcher.sessions, orphan)
	launched := len(rig.launcher.sessions)
	rig.launcher.mu.Unlock()

	if rec := rig.send(t, c.ID, "two"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "still running") {
		t.Errorf("send with a live harness = %d %s, want 409 naming the running harness", rec.Code, rec.Body)
	}
	if got := row(); got.Status != before.Status || got.Generation != before.Generation {
		t.Errorf("row after the refusal = status %q gen %d, want %q gen %d as before", got.Status, got.Generation, before.Status, before.Generation)
	}
	// The refusal names the blocking harness, so a stuck one can be removed.
	orphanName := fmt.Sprintf("harness-%d", launched-1)
	var refusal string
	for _, l := range strings.Split(rig.logs.String(), "\n") {
		if strings.Contains(l, "resume refused") {
			refusal = l
		}
	}
	if !strings.Contains(refusal, `"harnesses":["`+orphanName+`"]`) || !strings.Contains(refusal, c.ID) || !strings.Contains(refusal, `"level":"warn"`) {
		t.Errorf("refusal log = %q, want a warning naming %s and the session", refusal, orphanName)
	}

	rig.launcher.mu.Lock()
	rig.launcher.liveErr = errors.New("list pods: forbidden")
	rig.launcher.mu.Unlock()
	if rec := rig.send(t, c.ID, "two"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("send when the harnesses cannot be listed = %d %s, want 503", rec.Code, rec.Body)
	}
	if got := row(); got.Status != before.Status || got.Generation != before.Generation {
		t.Errorf("row after the 503 = status %q gen %d, want %q gen %d as before", got.Status, got.Generation, before.Status, before.Generation)
	}
	if n := len(rig.launcher.all()); n != launched {
		t.Fatalf("%d sessions after the refusals, want %d (nothing launched)", n, launched)
	}

	rig.launcher.mu.Lock()
	rig.launcher.liveErr = nil
	rig.launcher.mu.Unlock()
	orphan.end(nil)
	if rec := rig.send(t, c.ID, "two"); rec.Code != http.StatusAccepted {
		t.Fatalf("send once the orphan is gone = %d %s, want 202", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	if got := row(); got.Generation != before.Generation+1 {
		t.Errorf("generation after the resume = %d, want %d", got.Generation, before.Generation+1)
	}
}

// overlap is a rollout: old is the old API's runner, whose harnesses the
// new API (rig) cannot see (its own launcher), so only the generation
// fence stands between them. The old runner has session c idle
// between turns with its harness alive; the new API has resumed it and
// completed its turn.
type overlap struct {
	rig   *convAPIRig
	old   *sessionRunner
	oldL  *fakeLabLauncher
	c     string
	id    pgtype.UUID
	oldR  *sessionRun
	stale *fakeLabSession
	logs  *lockedLog
}

func newOverlap(t *testing.T) *overlap {
	t.Helper()
	o := &overlap{rig: newConvAPIRig(t, nil), logs: &lockedLog{}}
	plan := &sessionPlan{}
	o.oldL = &fakeLabLauncher{onPrompt: plan.answer}
	o.old = newSessionRunner(o.rig.db, zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(o.logs), zapcore.DebugLevel)))
	o.old.flushEvery = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); o.old.Wait() })
	if err := o.old.Start(ctx, o.oldL); err != nil {
		t.Fatal(err)
	}
	p, err := o.rig.api.plan(ctx, db.DefaultOrganization(), LabConfig{Harness: LabHarnessClaude, ProviderID: o.rig.provider, Model: "claude-test"})
	if err != nil {
		t.Fatal(err)
	}
	var pid, prov pgtype.UUID
	_ = pid.Scan(o.rig.project)
	_ = prov.Scan(o.rig.provider)
	if o.id, err = newUUID(); err != nil {
		t.Fatal(err)
	}
	o.c = uuidString(o.id)
	row, err := o.rig.db.CreateSession(ctx, sqlc.CreateSessionParams{
		ID: o.id, ProjectID: pid, CreatedBy: testSub, HarnessKind: LabHarnessClaude, ProviderID: prov,
		ProviderName: "Claude", Model: "claude-test", Status: SessionRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	if o.oldR, err = o.old.startSession(row, p, "one", nil); err != nil {
		t.Fatal(err)
	}
	o.rig.waitTurns(t, o.c, 1)
	o.stale = o.oldL.all()[0]

	// The new API takes the next message: the old run is not in flight on
	// it, so it resumes the session on a harness of its own.
	if rec := o.rig.send(t, o.c, "two"); rec.Code != http.StatusAccepted {
		t.Fatalf("send to the new API = %d %s, want 202", rec.Code, rec.Body)
	}
	o.rig.waitTurns(t, o.c, 2)
	// Get answers from the live run; wait for the store too. The
	// completion is written after the events of the same flush.
	waitUntil(t, "message 2 stored completed", func() bool {
		o.rig.db.mu.Lock()
		defer o.rig.db.mu.Unlock()
		ms := o.rig.db.messages[o.id]
		return len(ms) == 2 && ms[1].CompletedAt.Valid
	})
	return o
}

// check asserts the new run's row and events survived the old run: the
// claim's generation and two messages in the summary, and one seq-ordered
// stream of events from the two launches with nothing of the old harness's
// after the claim.
func (o *overlap) check(t *testing.T) {
	t.Helper()
	out := o.rig.get(t, o.c)
	o.rig.db.mu.Lock()
	gen := o.rig.db.convs[o.id].Generation
	evs := append([]sqlc.SessionEvent(nil), o.rig.db.events[o.id]...)
	o.rig.db.mu.Unlock()
	if gen != 2 {
		t.Errorf("generation = %d, want the new API's claim (2)", gen)
	}
	if s := out.Body.Conversation.Summary; s == nil || s.Messages != 2 || out.Body.Conversation.Status != SessionIdle {
		t.Errorf("after the old run ended: status %q summary %+v, want the new run's idle with 2 messages",
			out.Body.Conversation.Status, s)
	}
	hellos := 0
	for i, e := range evs {
		if e.Seq != int64(i+1) {
			t.Fatalf("event %d has seq %d", i, e.Seq)
		}
		if strings.Contains(string(e.Event), "late-old-harness") {
			t.Errorf("seq %d is the old harness's late event", e.Seq)
		}
		if e.Kind == "hello" {
			hellos++
		}
	}
	if hellos != 2 {
		t.Errorf("hello events = %d, want one per launch (2)", hellos)
	}
}

// TestSessionRolloutStaleFinishIsRefused: the old API's harness ends
// after the new API resumed the session, and the old run's final
// status, idle with its one-message summary, is refused rather than
// written over the new run's.
func TestSessionRolloutStaleFinishIsRefused(t *testing.T) {
	t.Parallel()
	o := newOverlap(t)
	o.stale.end(nil)
	waitDone(t, o.oldR)
	o.check(t)
}

// TestSessionRolloutStaleEventsAreRefused: the old API's harness sends
// an event after the new API resumed the session. Its seq is one the
// new run has already stored; the batch is refused by its generation
// rather than colliding, nothing of it is stored, and the old run stops
// its harness on its own.
func TestSessionRolloutStaleEventsAreRefused(t *testing.T) {
	t.Parallel()
	o := newOverlap(t)
	o.stale.send(lateHello())
	select {
	case <-o.oldR.finished:
	case <-time.After(loadFactor * 3 * time.Second):
		t.Fatal("the old run did not stop its harness and finish")
	}
	if n := o.stale.stopCount(); n < 1 {
		t.Errorf("old harness stops = %d, want the superseded run to stop it", n)
	}
	o.check(t)
	if logs := o.logs.String(); strings.Contains(logs, "duplicate key") || !strings.Contains(logs, "superseded by a newer launch") {
		t.Errorf("old run's log: want the refusal, not a seq key conflict:\n%s", logs)
	}
}

// TestSessionRunWritesAtItsRowsGeneration: a run writes at the
// generation of the row it was launched for, whatever that is, so none of
// its writes is refused. Under a run that wrote at some other generation
// its first write would be refused and the run would end itself, which the
// wait below also accepts, so the refusal shows as an assertion.
func TestSessionRunWritesAtItsRowsGeneration(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	rig.store.mu.Lock()
	rig.store.gen = 7
	rig.store.mu.Unlock()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	r, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 7}, labPlan{
		cfg: LabConfig{Harness: LabHarnessClaude}, env: map[string]string{"ANTHROPIC_API_KEY": convSecret},
		secret: []byte(convSecret), harness: LabHarness{Image: "registry.invalid/harness:1"},
	}, "one", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "message 1 completed, or the run ended", func() bool {
		select {
		case <-r.finished:
			return true
		default:
		}
		rig.store.mu.Lock()
		defer rig.store.mu.Unlock()
		return len(rig.store.complete) >= 1
	})
	rig.store.mu.Lock()
	refused, completed := rig.store.refused, len(rig.store.complete)
	rig.store.mu.Unlock()
	if refused != 0 || completed != 1 {
		t.Errorf("at generation 7: %d writes refused, %d messages completed; want 0 and 1", refused, completed)
	}
	r.requestStop()
	waitDone(t, r)
}

// TestSessionSweptRunStaysInterrupted (IMM-2129): a new server's sweep
// takes a session an old server has mid-turn to interrupted at the
// next generation; when the old harness then dies (the new server's
// Cleanup deletes it), the old run's final status, failed, is refused, and
// the session stays interrupted, so it can be resumed.
func TestSessionSweptRunStaysInterrupted(t *testing.T) {
	t.Parallel()
	db := newMemConvDB()
	plan := &sessionPlan{hang: map[int]bool{1: true}}
	oldL := &fakeLabLauncher{onPrompt: plan.answer}
	old := newSessionRunner(db, zap.NewNop())
	old.flushEvery = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); old.Wait() }()
	if err := old.Start(ctx, oldL); err != nil {
		t.Fatal(err)
	}
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	db.projects[project] = sqlc.Project{ID: project, Slug: "p", Name: "P"}
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	row, err := db.CreateSession(ctx, sqlc.CreateSessionParams{
		ID: id, ProjectID: project, CreatedBy: testSub, HarnessKind: LabHarnessClaude,
		ProviderName: "Claude", Model: "claude-test", Status: SessionRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	r, err := old.startSession(row, labPlan{
		cfg: LabConfig{Harness: LabHarnessClaude}, env: map[string]string{"ANTHROPIC_API_KEY": convSecret},
		secret: []byte(convSecret), harness: LabHarness{Image: "registry.invalid/harness:1"},
	}, "one", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "turn 1 in flight", func() bool {
		ss := oldL.all()
		return len(ss) == 1 && len(ss[0].promptList()) == 1
	})

	// The new server sweeps, then its Cleanup kills the old harness.
	if err := newSessionRunner(db, zap.NewNop()).Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	oldL.all()[0].end(errors.New("pod deleted"))
	waitDone(t, r)

	db.mu.Lock()
	got := db.convs[id]
	db.mu.Unlock()
	if got.Status != SessionInterrupted || got.Generation != 2 {
		t.Errorf("after the old harness died = status %q gen %d, want interrupted at 2", got.Status, got.Generation)
	}
}
