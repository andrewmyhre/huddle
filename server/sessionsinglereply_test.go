package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/client"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
)

// orderedConvStore is the fake store, noting at the final stopped status
// write whether the turn's completion and its turn_completed event were
// already stored (IMM-2222: the reply is stored before the stop).
type orderedConvStore struct {
	*fakeConvStore
	// atStop is set at the stopped write: the completions stored and
	// whether a turn_completed event was.
	atStop struct {
		seen      bool
		completed int
		reply     string
		event     bool
	}
}

func (s *orderedConvStore) SetSessionStatus(ctx context.Context, arg sqlc.SetSessionStatusParams) (sqlc.Session, error) {
	if arg.Status == SessionStopped {
		s.mu.Lock()
		s.atStop.seen, s.atStop.completed = true, len(s.complete)
		if len(s.complete) > 0 {
			s.atStop.reply = s.complete[0].Reply
		}
		for _, e := range s.events {
			if e.Kind == "turn_completed" {
				s.atStop.event = true
			}
		}
		s.mu.Unlock()
	}
	return s.fakeConvStore.SetSessionStatus(ctx, arg)
}

// singleReplyRig is a runner over store with one single-reply
// session, so a test can end it the ways a server does.
type singleReplyRig struct {
	runner   *sessionRunner
	launcher *fakeLabLauncher
	cancel   context.CancelFunc
	run      *sessionRun
}

// singleReplyOpts adjust the rig before the session starts: the
// provider and its limit at launch, fast liveness checks, a held Stop.
type singleReplyOpts struct {
	provider pgtype.UUID
	limit    *int32
	// lostTimeout, when set, is the runner's lostTimeout, checked every
	// 10ms (IMM-2201).
	lostTimeout time.Duration
	holdStop    chan struct{}
	// slots, when set, are the runner's provider slots.
	slots *providerSlots
	// serial, when set, is the launcher's serial gate.
	serial chan struct{}
}

// startSingleReply starts a single-reply session on a runner over
// store, the turn answered by plan, and returns its run.
func startSingleReply(t *testing.T, plan *sessionPlan, store sessionStore) *sessionRun {
	t.Helper()
	return newSingleReplyRig(t, plan, store, singleReplyOpts{}).run
}

func newSingleReplyRig(t *testing.T, plan *sessionPlan, store sessionStore, o singleReplyOpts) *singleReplyRig {
	t.Helper()
	rig := &singleReplyRig{launcher: &fakeLabLauncher{onPrompt: plan.answer, holdStop: o.holdStop, serial: o.serial}}
	rig.runner = newSessionRunner(store, zap.NewNop())
	rig.runner.flushEvery = 5 * time.Millisecond
	if o.lostTimeout > 0 {
		rig.runner.lostTimeout, rig.runner.lostCheck = o.lostTimeout, 10*time.Millisecond
	}
	if o.slots != nil {
		rig.runner.slots = o.slots
	}
	ctx, cancel := context.WithCancel(context.Background())
	rig.cancel = cancel
	if err := rig.runner.Start(ctx, rig.launcher); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); rig.runner.Wait() })
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	p := labPlan{
		cfg:      LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		provider: sqlc.Provider{ID: o.provider, Name: "p", ConcurrencyLimit: o.limit},
		env:      map[string]string{"ANTHROPIC_API_KEY": convSecret},
		secret:   []byte(convSecret),
		harness:  LabHarness{Image: "registry.invalid/harness:1"},
	}
	row := sqlc.Session{ID: id, ProjectID: project, Status: SessionRunning, Generation: 1, SingleReply: true}
	if rig.run, err = rig.runner.startSession(row, p, "one question", nil); err != nil {
		t.Fatal(err)
	}
	return rig
}

// waitFinished waits for the run to write its final status.
func (rig *singleReplyRig) waitFinished(t *testing.T) {
	t.Helper()
	select {
	case <-rig.run.finished:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the single-reply session did not finish")
	}
}

// TestSingleReplyNeverEndsResumable: however a single-reply session
// ends, its final status is stopped or failed, never idle or interrupted,
// since every message to it is refused (IMM-2222). A server shutdown
// mid-turn, or while its harness launches, fails it with end reason
// interrupted; a turn that completes
// while the shutdown is already stopping the harness stops it (the reply
// is stored); the deadline while it still waits for a provider slot fails
// it with end reason deadline.
func TestSingleReplyNeverEndsResumable(t *testing.T) {
	t.Parallel()
	t.Run("shutdown mid-turn", func(t *testing.T) {
		store := &fakeConvStore{gen: 1}
		rig := newSingleReplyRig(t, &sessionPlan{hang: map[int]bool{1: true}}, store, singleReplyOpts{})
		waitUntil(t, "the turn started", func() bool { store.mu.Lock(); defer store.mu.Unlock(); return len(store.starts) == 1 })
		rig.cancel()
		rig.waitFinished(t)
		if got := strings.Join(store.statusList(), ","); got != "running,failed" {
			t.Errorf("statuses = %s, want running,failed", got)
		}
		if s := store.lastSummary(t); s.EndReason != SessionEndInterrupted {
			t.Errorf("end reason = %q, want %q", s.EndReason, SessionEndInterrupted)
		}
	})
	t.Run("shutdown during launch", func(t *testing.T) {
		store := &fakeConvStore{gen: 1}
		// The serial gate is full, so Launch waits until the shutdown
		// cancels it and fails.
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
	})
	t.Run("stopped before its turn completed", func(t *testing.T) {
		store := &fakeConvStore{gen: 1}
		rig := newSingleReplyRig(t, &sessionPlan{hang: map[int]bool{1: true}}, store, singleReplyOpts{})
		waitUntil(t, "the turn started", func() bool { store.mu.Lock(); defer store.mu.Unlock(); return len(store.starts) == 1 })
		// As POST .../stop does.
		if !rig.run.requestStop() {
			t.Fatal("requestStop refused")
		}
		rig.waitFinished(t)
		if got := strings.Join(store.statusList(), ","); got != "running,stopped" {
			t.Errorf("statuses = %s, want running,stopped", got)
		}
		if s := store.lastSummary(t); s.EndReason != LabEndStopped {
			t.Errorf("end reason = %q, want %q", s.EndReason, LabEndStopped)
		}
	})
	t.Run("turn completes during shutdown", func(t *testing.T) {
		store := &fakeConvStore{gen: 1}
		hold := make(chan struct{})
		var release sync.Once
		t.Cleanup(func() { release.Do(func() { close(hold) }) })
		rig := newSingleReplyRig(t, &sessionPlan{hang: map[int]bool{1: true}}, store, singleReplyOpts{holdStop: hold})
		waitUntil(t, "the turn started", func() bool { store.mu.Lock(); defer store.mu.Unlock(); return len(store.starts) == 1 })
		rig.cancel()
		sess := rig.launcher.all()[0]
		waitUntil(t, "the stop requested", func() bool { return sess.stopCount() == 1 })
		sess.send(agentEvent("main", 900, &harnessv1.Message{Text: "late answer"}),
			agentEvent("main", 901, &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: "conv-" + rig.run.idStr + "-1", Success: true}))
		waitUntil(t, "the completion stored", func() bool { store.mu.Lock(); defer store.mu.Unlock(); return len(store.complete) == 1 })
		release.Do(func() { close(hold) })
		rig.waitFinished(t)
		if got := strings.Join(store.statusList(), ","); got != "running,stopped" {
			t.Errorf("statuses = %s, want running,stopped", got)
		}
		store.mu.Lock()
		reply := store.complete[0].Reply
		store.mu.Unlock()
		if reply != "late answer" {
			t.Errorf("reply = %q, want late answer", reply)
		}
	})
}

// TestSingleReplyStopsAfterItsTurn: a single-reply session stops
// itself once its first message's turn completes, success or failure. It
// ends stopped (end_reason stopped, as a user's stop), never writes idle,
// and its completion, reply and turn_completed event are stored before the
// stopped status.
func TestSingleReplyStopsAfterItsTurn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		fail  bool
		reply string
	}{
		{name: "a turn that succeeded", reply: "answer 1"},
		{name: "a turn that failed", fail: true, reply: ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			store := &orderedConvStore{fakeConvStore: &fakeConvStore{gen: 1}}
			r := startSingleReply(t, &sessionPlan{fail: map[int]bool{1: c.fail}}, store)
			select {
			case <-r.finished:
			case <-time.After(loadFactor * 5 * time.Second):
				t.Fatal("the single-reply session did not stop itself")
			}
			if got := strings.Join(store.statusList(), ","); got != "running,stopped" {
				t.Errorf("statuses = %s, want running,stopped (no idle)", got)
			}
			store.mu.Lock()
			at := store.atStop
			store.mu.Unlock()
			if !at.seen || at.completed != 1 || at.reply != c.reply || !at.event {
				t.Errorf("at the stopped write: %+v; want the completion (reply %q) and its turn_completed event stored", at, c.reply)
			}
			if s := store.lastSummary(t); s.EndReason != LabEndStopped {
				t.Errorf("end reason = %q, want %q", s.EndReason, LabEndStopped)
			}
		})
	}
}

// TestNotSingleReplyStaysIdle is the control: the same turn without
// single_reply leaves the session idle, in flight, waiting for more.
func TestNotSingleReplyStaysIdle(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{}
	rig := newConvRig(t, plan)
	r := rig.start(t, "one question")
	rig.waitCompleted(t, 1)
	waitUntil(t, "the idle write", func() bool { return strings.Join(rig.store.statusList(), ",") == "running,idle" })
	select {
	case <-r.finished:
		t.Fatal("a session without single_reply stopped after its turn")
	case <-time.After(50 * time.Millisecond):
	}
}

// singleReplyClient is the activity rig over a real HTTP server, with the
// Go client signed in as its admin.
func singleReplyClient(t *testing.T, plan *sessionPlan) (*activityRig, *client.Client) {
	t.Helper()
	rig := newActivityRig(t, plan)
	srv := httptest.NewServer(rig.h)
	t.Cleanup(srv.Close)
	return rig, client.New(srv.URL, srv.Client(), client.WithHeader("Cookie", SessionCookie+"="+testSessionID))
}

// TestClientSingleReply is the issue's acceptance over the real router and
// the Go client: WaitForReply returns the reply, the session is stopped
// within seconds, a follow-up is a 409, and the Activity row is marked.
func TestClientSingleReply(t *testing.T) {
	t.Parallel()
	rig, c := singleReplyClient(t, &sessionPlan{})
	ctx := context.Background()
	req, err := client.NewMessage().WithMessage("what is it?").
		WithProvider(&client.Provider{ID: rig.provider, Model: "claude-test"}).SingleReply().Build()
	if err != nil {
		t.Fatal(err)
	}
	sent, err := c.SendMessage(ctx, rig.project, req)
	if err != nil {
		t.Fatal(err)
	}
	if !sent.Session.SingleReply {
		t.Error("the create answer's session is not single_reply")
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Watch the turn from the start: it ends on the turn's TurnCompleted,
	// nil for a turn that succeeded, not a *SessionEndedError for the stop.
	completed := 0
	if err := sent.Watch(wctx, client.Handlers{TurnCompleted: func(client.TurnCompleted) error {
		completed++
		return nil
	}}); err != nil || completed != 1 {
		t.Errorf("Watch = %v after %d TurnCompleted, want nil after 1: the turn completed before the stop", err, completed)
	}
	m, err := c.WaitForReply(wctx, rig.project, sent.SessionID, sent.PromptID)
	if err != nil {
		t.Fatalf("WaitForReply = %v, want the reply", err)
	}
	if m.Reply != "answer 1" {
		t.Errorf("reply = %q, want answer 1", m.Reply)
	}
	start := time.Now()
	var d *client.SessionDetail
	waitUntil(t, "the session stopped", func() bool {
		d, err = c.GetSession(ctx, rig.project, sent.SessionID)
		return err == nil && d.Session.Status == SessionStopped
	})
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("stopped %v after the reply, want within seconds", took)
	}
	if !d.Session.SingleReply || len(d.Messages) != 1 || d.Messages[0].Reply != "answer 1" {
		t.Errorf("stopped session = %+v, messages %+v; want single_reply and the stored reply", d.Session, d.Messages)
	}
	_, err = c.SendMessage(ctx, rig.project, client.SendMessageRequest{SessionID: sent.SessionID, Message: "and then?"})
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
		t.Fatalf("follow-up = %v, want a 409", err)
	}
	rows, err := c.ListActivity(ctx, client.ActivityFilter{Statuses: []string{SessionStopped}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != sent.SessionID || !rows[0].SingleReply {
		t.Errorf("activity rows = %+v, want the session marked single_reply", rows)
	}
}

// TestSingleReplyFollowUpMidTurn: a follow-up sent while the one turn is
// still running is refused with 409 too, not queued behind a turn after
// which the session stops; nothing is added to the session. A
// session without single_reply takes it (the control).
func TestSingleReplyFollowUpMidTurn(t *testing.T) {
	t.Parallel()
	for _, single := range []bool{true, false} {
		rig, c := singleReplyClient(t, &sessionPlan{hang: map[int]bool{1: true}})
		ctx := context.Background()
		sent, err := c.SendMessage(ctx, rig.project, client.SendMessageRequest{
			Provider: &client.Provider{ID: rig.provider, Model: "claude-test"}, Message: "a long one", SingleReply: single,
		})
		if err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "the turn started", func() bool {
			d, err := c.GetSession(ctx, rig.project, sent.SessionID)
			return err == nil && len(d.Messages) == 1 && d.Messages[0].TurnID != ""
		})
		_, err = c.SendMessage(ctx, rig.project, client.SendMessageRequest{SessionID: sent.SessionID, Message: "and then?"})
		var apiErr *client.APIError
		refused := errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict
		if refused != single {
			t.Errorf("single_reply %v: follow-up mid-turn = %v; want refused with 409 only when single_reply", single, err)
		}
		d, err := c.GetSession(ctx, rig.project, sent.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if want := map[bool]int{true: 1, false: 2}[single]; len(d.Messages) != want {
			t.Errorf("single_reply %v: %d messages, want %d", single, len(d.Messages), want)
		}
	}
}

// TestSingleReplyGuardWhateverTheStatus: the 409 does not rest on the
// session having ended stopped. A single-reply row not in flight here
// in a status that would otherwise resume it (idle, interrupted), written
// directly, still refuses a message, and nothing is launched or added. The
// same row without single_reply resumes (the control).
func TestSingleReplyGuardWhateverTheStatus(t *testing.T) {
	t.Parallel()
	for _, status := range []string{SessionIdle, SessionInterrupted} {
		for _, single := range []bool{true, false} {
			rig := newConvAPIRig(t, nil)
			c := rig.create(t, "first")
			rig.waitTurns(t, c.ID, 1)
			rig.endIdle(t, c.ID, 0)
			id := mustUUID(t, c.ID)
			rig.db.mu.Lock()
			row := rig.db.convs[id]
			row.Status, row.SingleReply = status, single
			rig.db.convs[id] = row
			rig.db.mu.Unlock()
			launches := len(rig.launcher.all())
			rec := rig.send(t, c.ID, "again")
			if single {
				if rec.Code != http.StatusConflict {
					t.Errorf("%s single-reply: message = %d (%s), want 409", status, rec.Code, rec.Body)
				}
				if n := len(rig.launcher.all()); n != launches {
					t.Errorf("%s single-reply: %d harnesses launched by the message, want none", status, n-launches)
				}
				if got := rig.get(t, c.ID).Body.Messages; len(got) != 1 {
					t.Errorf("%s single-reply: %d messages, want only the first", status, len(got))
				}
				continue
			}
			if rec.Code != http.StatusAccepted {
				t.Errorf("%s control: message = %d (%s), want 202 (resumed)", status, rec.Code, rec.Body)
			}
		}
	}
}

// TestSingleReplyLiveStatusNeverIdle: between its turn completing and
// finish writing stopped, a single-reply run's live status is running, not
// idle (IMM-2222), so a GET on the way to the stop never shows a resumable
// status. The harness's Stop is held to keep the run in that window.
func TestSingleReplyLiveStatusNeverIdle(t *testing.T) {
	t.Parallel()
	store := &fakeConvStore{gen: 1}
	hold := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(hold) }) })
	rig := newSingleReplyRig(t, &sessionPlan{}, store, singleReplyOpts{holdStop: hold})
	waitUntil(t, "the completion stored", func() bool { store.mu.Lock(); defer store.mu.Unlock(); return len(store.complete) == 1 })
	sess := rig.launcher.all()[0]
	waitUntil(t, "the stop requested", func() bool { return sess.stopCount() == 1 })
	if status, _ := rig.run.live(); status != SessionRunning {
		t.Errorf("live status while stopping = %q, want running", status)
	}
	release.Do(func() { close(hold) })
	rig.waitFinished(t)
	if got := strings.Join(store.statusList(), ","); got != "running,stopped" {
		t.Errorf("statuses = %s, want running,stopped", got)
	}
}
