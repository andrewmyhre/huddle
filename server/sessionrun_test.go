package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests cover the session runner (IMM-2106) with a fake store
// and the fake launcher (harnessfakes_test.go) and scripted harness
// (sessionPlan, labsession_test.go). No test waits on a wall-clock timer:
// the idle timer is a fakeIdle the test fires.

// convSecret is the provider credential every session test hands the
// harness. Nothing stored may contain it.
const convSecret = "sk-ant-conv-SECRET-0123456789"

// fakeConvStore records every write in order. It fences them as the
// queries do: a write whose generation is not gen stores nothing (and
// refused counts it).
type fakeConvStore struct {
	mu       sync.Mutex
	gen      int64
	refused  int
	events   []sqlc.SessionEvent
	inserts  []sqlc.InsertSessionMessageParams
	starts   []sqlc.StartSessionMessageParams
	complete []sqlc.CompleteSessionMessageParams
	statuses []sqlc.SetSessionStatusParams
	consumes []sqlc.ConsumeSessionMessageParams
	unqueues []sqlc.UnqueueSessionMessagesParams
	// branches are the stored branch writes (IMM-2952).
	branches []sqlc.SetSessionBranchParams
	// pullRequests are the reported pull requests written (IMM-2954).
	pullRequests []sqlc.SetSessionPullRequestParams
	// branchErr, when set, fails every branch write.
	branchErr error
	// priorities are the stored priority writes (IMM-2025).
	priorities []sqlc.SetSessionMessagePriorityParams
	// queuedIDs is what ListSessionsWithQueuedMessages answers.
	queuedIDs []pgtype.UUID
	swept     int
	// sweptRows is how many sessions MarkRunningSessionsInterrupted reports it changed.
	sweptRows int64
	// nulRefused counts writes refused for a NUL in a jsonb value, as
	// Postgres refuses \u0000 in jsonb.
	nulRefused int
	// insertErr, when set, fails every message insert.
	insertErr error
	// spentSweeps records each DeleteSpentSessionAttachments's session
	// (IMM-2220); an invalid id is the all-sessions sweep.
	spentSweeps []pgtype.UUID
	// statusHook, when set, runs in SetSessionStatus before the write,
	// with the lock released: a test holds a final status write with it.
	statusHook func(sqlc.SetSessionStatusParams)
}

// fencedLocked reports whether a write at gen is refused. f.mu must be held.
func (f *fakeConvStore) fencedLocked(gen int64) bool {
	if gen != f.gen {
		f.refused++
		return true
	}
	return false
}

// claim moves the session to its next generation, as
// ResumeSession does, and returns it.
func (f *fakeConvStore) claim() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gen++
	return f.gen
}

func (f *fakeConvStore) AppendSessionEvents(_ context.Context, arg sqlc.AppendSessionEventsParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fencedLocked(arg.Generation) {
		return 0, nil
	}
	for _, e := range arg.Events {
		if jsonbRefuses([]byte(e)) {
			f.nulRefused++
			return 0, errors.New("unsupported Unicode escape sequence: \\u0000 cannot be converted to text")
		}
	}
	for i := range arg.Seqs {
		f.events = append(f.events, sqlc.SessionEvent{
			SessionID: arg.SessionID, Seq: arg.Seqs[i], ReceivedAt: arg.ReceivedAts[i],
			Kind: arg.Kinds[i], Event: []byte(arg.Events[i]),
		})
	}
	return int64(len(arg.Seqs)), nil
}

func (f *fakeConvStore) InsertSessionMessage(_ context.Context, arg sqlc.InsertSessionMessageParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fencedLocked(arg.Generation) {
		return 0, nil
	}
	if f.insertErr != nil {
		return 0, f.insertErr
	}
	f.inserts = append(f.inserts, arg)
	return 1, nil
}

func (f *fakeConvStore) StartSessionMessage(_ context.Context, arg sqlc.StartSessionMessageParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fencedLocked(arg.Generation) {
		return 0, nil
	}
	f.starts = append(f.starts, arg)
	return 1, nil
}

func (f *fakeConvStore) CompleteSessionMessage(_ context.Context, arg sqlc.CompleteSessionMessageParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fencedLocked(arg.Generation) {
		return 0, nil
	}
	f.complete = append(f.complete, arg)
	return 1, nil
}

func (f *fakeConvStore) SetSessionStatus(_ context.Context, arg sqlc.SetSessionStatusParams) (sqlc.Session, error) {
	f.mu.Lock()
	hook := f.statusHook
	f.mu.Unlock()
	if hook != nil {
		hook(arg)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fencedLocked(arg.Generation) {
		return sqlc.Session{}, pgx.ErrNoRows
	}
	if jsonbRefuses(arg.Summary) {
		f.nulRefused++
		return sqlc.Session{}, errors.New("unsupported Unicode escape sequence: \\u0000 cannot be converted to text")
	}
	f.statuses = append(f.statuses, arg)
	return sqlc.Session{ID: arg.ID, Status: arg.Status, Summary: arg.Summary, Generation: arg.Generation}, nil
}

func (f *fakeConvStore) ConsumeSessionMessage(_ context.Context, arg sqlc.ConsumeSessionMessageParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fencedLocked(arg.Generation) {
		return 0, nil
	}
	f.consumes = append(f.consumes, arg)
	return 1, nil
}

func (f *fakeConvStore) SetSessionMessagePriority(_ context.Context, arg sqlc.SetSessionMessagePriorityParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fencedLocked(arg.Generation) {
		return 0, nil
	}
	f.priorities = append(f.priorities, arg)
	return 1, nil
}

func (f *fakeConvStore) SetSessionPullRequest(_ context.Context, arg sqlc.SetSessionPullRequestParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fencedLocked(arg.Generation) {
		return 0, nil
	}
	f.pullRequests = append(f.pullRequests, arg)
	return 1, nil
}

func (f *fakeConvStore) SetSessionBranch(_ context.Context, arg sqlc.SetSessionBranchParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.branchErr != nil {
		return 0, f.branchErr
	}
	if f.fencedLocked(arg.Generation) {
		return 0, nil
	}
	f.branches = append(f.branches, arg)
	return 1, nil
}

func (f *fakeConvStore) UnqueueSessionMessages(_ context.Context, arg sqlc.UnqueueSessionMessagesParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fencedLocked(arg.Generation) {
		return 0, nil
	}
	f.unqueues = append(f.unqueues, arg)
	return 1, nil
}

func (f *fakeConvStore) ListSessionsWithQueuedMessages(context.Context) ([]pgtype.UUID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pgtype.UUID(nil), f.queuedIDs...), nil
}

func (f *fakeConvStore) DeleteSpentSessionAttachments(_ context.Context, id pgtype.UUID) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spentSweeps = append(f.spentSweeps, id)
	return 0, nil
}

func (f *fakeConvStore) MarkRunningSessionsInterrupted(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.swept++
	return f.sweptRows, nil
}

// jsonbRefuses reports whether Postgres jsonb would refuse b: a NUL in any
// string or key (written \u0000; jsonb has no way to store it).
func jsonbRefuses(b []byte) bool {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return false
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch v := v.(type) {
		case string:
			return strings.Contains(v, "\x00")
		case []any:
			for _, e := range v {
				if walk(e) {
					return true
				}
			}
		case map[string]any:
			for k, e := range v {
				if strings.Contains(k, "\x00") || walk(e) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}

// statusList is every status written, in order.
func (f *fakeConvStore) statusList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.statuses))
	for _, s := range f.statuses {
		out = append(out, s.Status)
	}
	return out
}

// lastSummary is the summary of the latest status write.
func (f *fakeConvStore) lastSummary(t *testing.T) LabRunSummary {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var s LabRunSummary
	if len(f.statuses) == 0 {
		t.Fatal("no status written")
	}
	if err := json.Unmarshal(f.statuses[len(f.statuses)-1].Summary, &s); err != nil {
		t.Fatalf("summary: %v", err)
	}
	return s
}

// everything is every stored byte, for the credential check.
func (f *fakeConvStore) everything() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	for _, e := range f.events {
		b.Write(e.Event)
	}
	for _, m := range f.inserts {
		b.WriteString(m.Prompt)
		b.Write(m.OutputSchema)
	}
	for _, m := range f.complete {
		b.WriteString(m.Error)
		b.Write(m.StructuredOutput)
	}
	for _, s := range f.statuses {
		b.Write(s.Summary)
	}
	return b.String()
}

type convRig struct {
	store    *fakeConvStore
	launcher *fakeLabLauncher
	runner   *sessionRunner
	logs     *lockedLog
	cancel   context.CancelFunc
	project  pgtype.UUID
}

func newConvRig(t *testing.T, plan *sessionPlan) *convRig {
	t.Helper()
	// Generation 1, as a new row has, so a write that drops the run's
	// generation is refused and shows up missing.
	rig := &convRig{store: &fakeConvStore{gen: 1}, launcher: &fakeLabLauncher{onPrompt: plan.answer}, logs: &lockedLog{}}
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(rig.logs), zapcore.DebugLevel))
	rig.runner = newSessionRunner(rig.store, log)
	rig.runner.flushEvery = 5 * time.Millisecond
	var err error
	if rig.project, err = newUUID(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	rig.cancel = cancel
	if err := rig.runner.Start(ctx, rig.launcher); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		// Bounded, so a goroutine a mutant leaves blocked fails the test
		// rather than hanging the package until go test's timeout.
		waitRunner(t, rig.runner, 10*time.Second)
		if s := rig.store.everything() + rig.logs.String(); strings.Contains(s, convSecret) {
			t.Error("the credential was stored or logged")
		}
	})
	return rig
}

// start starts a session whose first message is first.
func (rig *convRig) start(t *testing.T, first string) *sessionRun {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	p := labPlan{
		cfg:     LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:  []byte(convSecret),
		harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
	}
	r, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1}, p, first, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// waitCompleted waits until n messages have been stored as completed. It
// gates on the message write, not the status write, so a missing status
// write fails assertStatuses rather than timing out here.
func (rig *convRig) waitCompleted(t *testing.T, n int) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("%d messages completed", n), func() bool {
		rig.store.mu.Lock()
		defer rig.store.mu.Unlock()
		return len(rig.store.complete) >= n
	})
}

// assertStatuses checks every status written, in order. Call it once the
// session has finished: finish runs after the writer drains, so every
// write is in by then.
func (rig *convRig) assertStatuses(t *testing.T, want ...string) {
	t.Helper()
	if got := rig.store.statusList(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("statuses = %v, want %v", got, want)
	}
}

// waitTurnStarted waits until the first turn's TurnStarted is stored. The
// fake harness sends it from inside Prompt, on the run goroutine, so once it
// is stored Prompt has returned and the test may end the session.
func (rig *convRig) waitTurnStarted(t *testing.T) {
	t.Helper()
	waitUntil(t, "turn started", func() bool {
		rig.store.mu.Lock()
		defer rig.store.mu.Unlock()
		for _, e := range rig.store.events {
			if e.Kind == "turn_started" {
				return true
			}
		}
		return false
	})
}

// waitDone waits for the session goroutine to finish.
func waitDone(t *testing.T, r *sessionRun) {
	t.Helper()
	select {
	case <-r.finished:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the session did not finish")
	}
}

// TestSessionTwoMessagesThenStop: the first message goes on Hello, the
// row is running while each turn is in flight and idle after it, a second
// message gets the next prompt id, each message is stored and completed with
// its turn, events are stored in seq order with the credential scrubbed, and
// a stop finishes it stopped. After the stop it takes no message.
func TestSessionTwoMessagesThenStop(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{tools: map[int]int{1: 1}}
	rig := newConvRig(t, plan)
	// The harness echoes the credential once; it must be scrubbed.
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		s.send(agentEvent("main", plan.next(), &harnessv1.Message{Text: "key " + s.spec.Env["ANTHROPIC_API_KEY"]}))
		plan.answer(s, promptID)
	}
	r := rig.start(t, "hello")
	rig.waitCompleted(t, 1)

	p, err := r.sendPrompt(context.Background(), "and again", "u1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "conv-" + r.idStr + "-2"; p.PromptID != want || p.N != 2 {
		t.Fatalf("second prompt = %+v, want id %s", p, want)
	}
	rig.waitCompleted(t, 2)

	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionIdle, SessionRunning, SessionIdle, SessionStopped)
	if r.requestStop() {
		t.Error("a second stop was accepted")
	}
	if _, err := r.sendPrompt(context.Background(), "late", "u1", nil); !errors.Is(err, errLabRunEnded) {
		t.Errorf("prompt after stop = %v, want errLabRunEnded", err)
	}

	sessions := rig.launcher.all()
	if len(sessions) != 1 {
		t.Fatalf("launched %d sessions, want 1", len(sessions))
	}
	if got, want := strings.Join(sessions[0].promptList(), ";"),
		fmt.Sprintf("conv-%s-1|hello;conv-%s-2|and again", r.idStr, r.idStr); got != want {
		t.Errorf("prompts sent = %q, want %q", got, want)
	}
	if n := sessions[0].stopCount(); n != 1 {
		t.Errorf("stops = %d, want 1", n)
	}

	st := rig.store
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.inserts) != 2 || st.inserts[0].N != 1 || st.inserts[1].N != 2 ||
		st.inserts[0].PromptID != "conv-"+r.idStr+"-1" || st.inserts[1].Prompt != "and again" {
		t.Errorf("messages inserted = %+v", st.inserts)
	}
	if len(st.complete) != 2 {
		t.Fatalf("messages completed = %+v", st.complete)
	}
	for i, c := range st.complete {
		if c.N != int32(i+1) || c.TurnID != fmt.Sprintf("turn-%d", i+1) || !c.Success.Valid || !c.Success.Bool || !c.CompletedAt.Valid {
			t.Errorf("completion %d = %+v", i, c)
		}
	}
	if len(st.events) == 0 || st.events[0].Kind != "hello" {
		t.Fatalf("events = %d, first %+v", len(st.events), st.events)
	}
	for i, e := range st.events {
		if e.Seq != int64(i+1) || e.SessionID != r.id {
			t.Fatalf("event %d: seq %d session %v", i, e.Seq, e.SessionID)
		}
	}
	var s LabRunSummary
	if err := json.Unmarshal(st.statuses[len(st.statuses)-1].Summary, &s); err != nil {
		t.Fatal(err)
	}
	if s.Prompts != 2 || s.Turns != 2 || s.EndReason != LabEndStopped || s.FinalAnswer != "answer 2" {
		t.Errorf("final summary = %+v", s)
	}
}

// TestSessionLaunchesOnProjectVolumes: the launch spec names the
// project, never scratch, with the plan's harness and env.
func TestSessionLaunchesOnProjectVolumes(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	r := rig.start(t, "hi")
	rig.waitCompleted(t, 1)
	spec := rig.launcher.all()[0].spec
	if spec.ProjectID != uuidString(rig.project) || spec.Scratch {
		t.Errorf("spec ProjectID %q Scratch %v, want %q and false", spec.ProjectID, spec.Scratch, uuidString(rig.project))
	}
	if spec.ProjectID == r.idStr {
		t.Error("the spec names the session, not its project")
	}
	if spec.HarnessKind != LabHarnessClaude || spec.Image != "registry.invalid/harness:1" || spec.Env["ANTHROPIC_API_KEY"] != convSecret {
		t.Errorf("spec = %+v", spec)
	}
	if rig.store.swept != 1 {
		t.Errorf("Start swept %d times, want 1", rig.store.swept)
	}
}

// TestSessionHasNoIdleTimeout (IMM-2638): a session whose agents
// are all idle is not stopped however long it sits. The clock moves a day
// while the lost check ticks (10ms real time, the one real wait here: the
// claim is that nothing ever happens, so only a window can observe it), and
// the run is then still live, its harness not stopped, and takes a second
// message on the same harness. Only a stop ends it.
func TestSessionHasNoIdleTimeout(t *testing.T) {
	t.Parallel()
	// The clock below cannot catch a timer that runs on real time, which a
	// restored idle timer would (realTimer, 15 minutes): the runner must
	// have no idle-timeout field or setting at all.
	rt := reflect.TypeOf(sessionRunner{})
	for i := 0; i < rt.NumField(); i++ {
		if n := strings.ToLower(rt.Field(i).Name); strings.Contains(n, "idle") {
			t.Errorf("sessionRunner has field %s: the idle timeout was removed (IMM-2638)", rt.Field(i).Name)
		}
	}
	rig := newConvRig(t, &sessionPlan{})
	clock := &labClock{t: time.Now()}
	rig.runner.now = clock.now
	rig.fastLiveness(time.Hour)
	r := rig.start(t, "hi")
	rig.waitCompleted(t, 1)
	clock.advance(24 * time.Hour)
	time.Sleep(100 * time.Millisecond)
	if finished(r) {
		t.Fatal("the session ended a day after its turn")
	}
	if n := rig.launcher.all()[0].stopCount(); n != 0 {
		t.Fatalf("stops = %d after a day idle, want 0", n)
	}
	if _, err := r.sendPrompt(context.Background(), "again", "u1", nil); err != nil {
		t.Fatalf("a message after a day idle: %v", err)
	}
	rig.waitCompleted(t, 2)
	if got := len(rig.launcher.all()); got != 1 {
		t.Errorf("launched %d harnesses, want 1", got)
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
}

// TestSessionHarnessDiesMidTurn: the harness's stream breaking while a
// turn is in flight fails the session, with no idle status written.
func TestSessionHarnessDiesMidTurn(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	rig.launcher.all()[0].end(errors.New("pod evicted"))
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionFailed)
	s := rig.store.lastSummary(t)
	if !strings.Contains(strings.Join(s.Errors, "|"), "pod evicted") {
		t.Errorf("errors = %v, want the stream's error", s.Errors)
	}
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	if len(rig.store.complete) != 0 {
		t.Errorf("a message completed: %+v", rig.store.complete)
	}
}

// TestSessionHarnessEndsCleanlyMidTurn: a stream that ends with no
// error mid-turn still fails the session: its answer never came.
func TestSessionHarnessEndsCleanlyMidTurn(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	rig.launcher.all()[0].end(nil)
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionFailed)
}

// TestSessionStopMidTurn: a stop while a turn is in flight ends it
// stopped. (A message sent meanwhile is queued: see
// TestSessionStopDropsQueuedMessages.)
func TestSessionStopMidTurn(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionStopped)
}

// TestSessionCancelEndsStopped: a cancel of the run's own context (not
// the server's) is an intentional end, so the session ends stopped,
// not failed, with no error recorded for it (IMM-2156). Mid-turn and
// between turns alike.
func TestSessionCancelEndsStopped(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	r.cancel()
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionStopped)
	s := rig.store.lastSummary(t)
	if s.EndReason != LabEndStopped {
		t.Errorf("end reason %q, want %q", s.EndReason, LabEndStopped)
	}
	for _, e := range s.Errors {
		if strings.Contains(e, "cancel") {
			t.Errorf("a cancel recorded as an error: %q", e)
		}
	}

	rig2 := newConvRig(t, &sessionPlan{})
	r2 := rig2.start(t, "hi")
	rig2.waitCompleted(t, 1)
	r2.cancel()
	waitDone(t, r2)
	rig2.assertStatuses(t, SessionRunning, SessionIdle, SessionStopped)
}

// TestSessionCancelKeepsAnEndingAlreadyUnderway: a cancel that comes
// once the session is already ending for another reason (here the
// deadline mid-turn, which fails it) does not turn that ending into
// stopped, the same rule as a user's stop.
func TestSessionCancelKeepsAnEndingAlreadyUnderway(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	r.mu.Lock()
	r.fatal, r.closing = true, true
	r.endedLocked(LabEndDeadline)
	r.mu.Unlock()
	r.cancel()
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionFailed)
}

// TestSessionShutdownBetweenTurnsEndsIdle: the server's shutdown
// between turns loses nothing, so the session stays idle; mid-turn it
// is interrupted.
func TestSessionShutdownBetweenTurnsEndsIdle(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	r := rig.start(t, "hi")
	rig.waitCompleted(t, 1)
	rig.cancel()
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionIdle, SessionIdle)

	rig2 := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	r2 := rig2.start(t, "hi")
	rig2.waitTurnStarted(t)
	rig2.cancel()
	waitDone(t, r2)
	rig2.assertStatuses(t, SessionRunning, SessionInterrupted)
}

// TestSessionStoresThroughPostgres runs a two-message session
// against the real queries: both messages are stored and completed with
// their turns, the events are stored, and the row ends stopped with its
// summary. It needs HUDDLE_TEST_DATABASE_URL, like the lab's tests.
func TestSessionStoresThroughPostgres(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testDBPool(t)
	q := sqlc.New(pool)
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		VALUES ($1, 'conv-run', 'Conv', 'u1', false, $2)`, project, db.DefaultOrganization()); err != nil {
		t.Fatalf("insert project: %v", err)
	}
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	// Start first, as the server does: its sweep would take a row created
	// running before it to interrupted, at the next generation.
	plan := &sessionPlan{}
	launcher := &fakeLabLauncher{onPrompt: plan.answer}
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
	completed := func(n int) bool {
		ms, err := q.ListSessionMessages(ctx, id)
		return err == nil && len(ms) >= n && ms[n-1].CompletedAt.Valid
	}
	waitUntil(t, "message 1 completed", func() bool { return completed(1) })
	waitUntil(t, "status idle", func() bool {
		c, err := q.GetSession(ctx, id)
		return err == nil && c.Status == SessionIdle
	})
	if _, err := r.sendPrompt(ctx, "two", "u1", nil); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "message 2 completed", func() bool { return completed(2) })
	r.requestStop()
	waitDone(t, r)

	c, err := q.GetSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != SessionStopped || len(c.Summary) == 0 {
		t.Errorf("final row status %q summary %q", c.Status, c.Summary)
	}
	ms, err := q.ListSessionMessages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 || ms[0].PromptID != "conv-"+r.idStr+"-1" || ms[1].TurnID != "turn-2" || !ms[1].Success.Bool {
		t.Errorf("messages = %+v", ms)
	}
	evs, err := q.ListSessionEventsAfter(ctx, sqlc.ListSessionEventsAfterParams{SessionID: id, After: 0, RowLimit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) == 0 || evs[0].Kind != "hello" {
		t.Errorf("events = %d", len(evs))
	}
}

// storedMessages is the fake store's messages as ListSessionMessages
// would return them.
func (f *fakeConvStore) storedMessages() []sqlc.SessionMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]sqlc.SessionMessage, 0, len(f.inserts))
	for _, in := range f.inserts {
		m := sqlc.SessionMessage{SessionID: in.SessionID, N: in.N, PromptID: in.PromptID, Prompt: in.Prompt, SentAt: in.SentAt,
			CreatedBy: in.CreatedBy, OutputSchema: in.OutputSchema, Queued: true, Fresh: in.Fresh}
		for _, st := range f.starts {
			if st.N == in.N && m.TurnID == "" {
				m.TurnID = st.TurnID
			}
		}
		for _, c := range f.consumes {
			if c.N == in.N && !m.ConsumedAt.Valid {
				m.ConsumedAt, m.Queued = c.ConsumedAt, false
			}
		}
		for _, c := range f.complete {
			if c.N == in.N {
				m.TurnID, m.CompletedAt, m.Success, m.Queued = c.TurnID, c.CompletedAt, c.Success, false
			}
		}
		if len(f.unqueues) > 0 {
			m.Queued = false
		}
		out = append(out, m)
	}
	return out
}

// endIdle runs a one-message session and ends it idle by its idle
// timeout, returning its row as stored.
func (rig *convRig) endIdle(t *testing.T) (*sessionRun, sqlc.Session) {
	t.Helper()
	r := rig.start(t, "my name is Ada")
	rig.waitCompleted(t, 1)
	endBetweenTurns(t, r)
	waitDone(t, r)
	rig.store.mu.Lock()
	last := rig.store.statuses[len(rig.store.statuses)-1]
	rig.store.mu.Unlock()
	return r, sqlc.Session{ID: r.id, ProjectID: rig.project, Status: last.Status, Summary: last.Summary, Generation: r.gen}
}

// resume resumes row with text, continuing from what the fake store holds.
func (rig *convRig) resume(t *testing.T, row sqlc.Session, text string) (*sessionRun, LabPrompt, error) {
	t.Helper()
	rig.store.mu.Lock()
	last := int64(len(rig.store.events))
	rig.store.mu.Unlock()
	p := labPlan{
		cfg:     LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:  []byte(convSecret),
		harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
	}
	from := sessionResume{from: row.Status, messages: rig.store.storedMessages(), lastSeq: last}
	row.Status, row.Generation = SessionRunning, rig.store.claim()
	return rig.runner.resumeSession(row, p, text, nil, from)
}

// TestSessionResumeContinues (IMM-2010): a session that ended
// idle is relaunched on the same SDK session (HUDDLE_SESSION_ID is the
// session id on both launches), its next message is numbered after the
// stored one and sent on Hello, its events follow the stored seqs, and its
// summary carries the stored one forward.
func TestSessionResumeContinues(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	r1, row := rig.endIdle(t)
	rig.store.mu.Lock()
	firstEvents := len(rig.store.events)
	rig.store.mu.Unlock()

	r2, sent, err := rig.resume(t, row, "what is my name?")
	if err != nil {
		t.Fatal(err)
	}
	if want := "conv-" + r1.idStr + "-2"; sent.N != 2 || sent.PromptID != want || sent.Prompt != "what is my name?" {
		t.Errorf("resumed message = %+v, want n 2 id %s", sent, want)
	}
	if msgs := r2.liveMessages(); len(msgs) != 2 || msgs[0].Message != "my name is Ada" || msgs[0].Success == nil || !*msgs[0].Success {
		t.Errorf("live messages = %+v, want the stored one then the new one", msgs)
	}
	rig.waitCompleted(t, 2)
	if !r2.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r2)
	rig.assertStatuses(t, SessionRunning, SessionIdle, SessionIdle,
		SessionRunning, SessionIdle, SessionStopped)

	sessions := rig.launcher.all()
	if len(sessions) != 2 {
		t.Fatalf("launched %d sessions, want 2", len(sessions))
	}
	for i, s := range sessions {
		if got := s.spec.Env[SessionIDEnv]; got != r1.idStr {
			t.Errorf("launch %d: %s = %q, want the session id %q", i, SessionIDEnv, got, r1.idStr)
		}
		if s.spec.Env["ANTHROPIC_API_KEY"] != convSecret || s.spec.ProjectID != uuidString(rig.project) || s.spec.Scratch {
			t.Errorf("launch %d spec = %+v", i, s.spec)
		}
	}
	if got, want := strings.Join(sessions[1].promptList(), ";"), fmt.Sprintf("conv-%s-2|what is my name?", r1.idStr); got != want {
		t.Errorf("resumed launch prompts = %q, want %q", got, want)
	}

	st := rig.store
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.inserts) != 2 || st.inserts[1].N != 2 || st.inserts[1].PromptID != "conv-"+r1.idStr+"-2" {
		t.Errorf("messages inserted = %+v", st.inserts)
	}
	if len(st.complete) != 2 || st.complete[1].N != 2 || st.complete[1].TurnID != "turn-2" {
		t.Errorf("messages completed = %+v", st.complete)
	}
	for i, e := range st.events {
		if e.Seq != int64(i+1) {
			t.Fatalf("event %d has seq %d: the resumed run did not continue the stored seqs", i, e.Seq)
		}
	}
	if st.events[firstEvents].Kind != "hello" {
		t.Errorf("first resumed event = %q, want the new harness's hello", st.events[firstEvents].Kind)
	}
	var s LabRunSummary
	if err := json.Unmarshal(st.statuses[len(st.statuses)-1].Summary, &s); err != nil {
		t.Fatal(err)
	}
	if s.Prompts != 2 || s.Turns != 2 || s.Events != int64(len(st.events)) || s.FinalAnswer != "answer 2" || s.EndReason != LabEndStopped {
		t.Errorf("final summary = %+v, want 2 prompts, 2 turns, %d events", s, len(st.events))
	}
}

// TestSessionResumeWithoutHello: a resume whose harness never says
// Hello, or never launches, puts the session back as it was (idle or
// interrupted), so it can be resumed again: the agent saw nothing.
func TestSessionResumeWithoutHello(t *testing.T) {
	t.Parallel()
	for _, from := range []string{SessionIdle, SessionInterrupted} {
		t.Run(from+"/no hello", func(t *testing.T) {
			rig := newConvRig(t, &sessionPlan{})
			_, row := rig.endIdle(t)
			row.Status = from
			rig.launcher.mu.Lock()
			rig.launcher.noHello = true
			rig.launcher.mu.Unlock()
			r, _, err := rig.resume(t, row, "again")
			if err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "relaunched", func() bool { return len(rig.launcher.all()) == 2 })
			rig.launcher.all()[1].end(nil)
			waitDone(t, r)
			rig.assertStatuses(t, SessionRunning, SessionIdle, SessionIdle, SessionRunning, from)
			if n := len(rig.launcher.all()[1].promptList()); n != 0 {
				t.Errorf("prompts sent = %d, want none", n)
			}
		})
		t.Run(from+"/launch fails", func(t *testing.T) {
			rig := newConvRig(t, &sessionPlan{})
			_, row := rig.endIdle(t)
			row.Status = from
			rig.launcher.mu.Lock()
			rig.launcher.err = errors.New("no capacity")
			rig.launcher.mu.Unlock()
			r, _, err := rig.resume(t, row, "again")
			if err != nil {
				t.Fatal(err)
			}
			waitDone(t, r)
			rig.assertStatuses(t, SessionRunning, SessionIdle, SessionIdle, SessionRunning, from)
			if s := rig.store.lastSummary(t); !strings.Contains(strings.Join(s.Errors, "|"), "no capacity") || s.Prompts != 2 {
				t.Errorf("summary = %+v, want the launch error and 2 messages", s)
			}
		})
	}
}

// TestSessionResumeRefusedWhileInFlight: a session already in
// flight here cannot be resumed a second time.
func TestSessionResumeRefusedWhileInFlight(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	r := rig.start(t, "hi")
	rig.waitCompleted(t, 1)
	if _, _, err := rig.resume(t, sqlc.Session{ID: r.id, ProjectID: rig.project, Status: SessionIdle}, "again"); !errors.Is(err, errSessionInFlight) {
		t.Errorf("resume while in flight = %v, want errSessionInFlight", err)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Errorf("launched %d sessions, want 1", n)
	}
}

// TestSessionResumable pins which endings can be resumed.
func TestSessionResumable(t *testing.T) {
	t.Parallel()
	for status, want := range map[string]bool{
		SessionIdle: true, SessionInterrupted: true,
		SessionRunning: false, SessionStopped: false, SessionFailed: false,
	} {
		if got := sessionResumable(status); got != want {
			t.Errorf("sessionResumable(%q) = %v, want %v", status, got, want)
		}
	}
}

// TestMergePriorSummary: a resumed run's counts are added to the stored
// ones, the stored errors come first within the cap, and the stored final
// answer stands until the run has one of its own.
func TestMergePriorSummary(t *testing.T) {
	t.Parallel()
	prior := LabRunSummary{WallTimeMS: 10, TotalTimeMS: 100, Prompts: 1, Turns: 1, ToolCalls: 2, SubAgents: 1,
		ErrorCount: 1, Errors: []string{"old"}, FinalAnswer: "before", Events: 7, EndReason: LabEndIdleTimeout}
	s := &LabRunSummary{WallTimeMS: 5, TotalTimeMS: 50, Prompts: 1, Turns: 1, ToolCalls: 1, ErrorCount: 1, Errors: []string{"new"}, Events: 3}
	mergePriorSummary(s, prior)
	want := LabRunSummary{WallTimeMS: 15, TotalTimeMS: 150, Prompts: 2, Turns: 2, ToolCalls: 3, SubAgents: 1,
		ErrorCount: 2, Errors: []string{"old", "new"}, FinalAnswer: "before", Events: 10}
	if fmt.Sprint(*s) != fmt.Sprint(want) {
		t.Errorf("merged = %+v, want %+v", *s, want)
	}
	s = &LabRunSummary{FinalAnswer: "after", Errors: []string{"x"}}
	full := LabRunSummary{Errors: make([]string, maxLabErrors)}
	mergePriorSummary(s, full)
	if s.FinalAnswer != "after" || len(s.Errors) != maxLabErrors {
		t.Errorf("final answer %q, %d errors, want after and %d", s.FinalAnswer, len(s.Errors), maxLabErrors)
	}
}

// TestSessionResumeThroughPostgres (IMM-2010) resumes a session
// against the real queries: ResumeSession claims only an idle or
// interrupted row, LastSessionEventSeq is the stored maximum, and the
// resumed run's message and events are stored after the first run's
// without a key conflict. It needs HUDDLE_TEST_DATABASE_URL.
func TestSessionResumeThroughPostgres(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testDBPool(t)
	q := sqlc.New(pool)
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		VALUES ($1, 'conv-resume', 'Conv', 'u1', false, $2)`, project, db.DefaultOrganization()); err != nil {
		t.Fatalf("insert project: %v", err)
	}
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	plan := &sessionPlan{}
	launcher := &fakeLabLauncher{onPrompt: plan.answer}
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
	if last, err := q.LastSessionEventSeq(ctx, id); err != nil || last != 0 {
		t.Fatalf("last seq of a new session = %d, %v; want 0", last, err)
	}
	if _, err := q.ResumeSession(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("resume a running session = %v, want no rows", err)
	}
	p := labPlan{
		cfg: LabConfig{Harness: LabHarnessClaude}, env: map[string]string{"ANTHROPIC_API_KEY": convSecret},
		secret: []byte(convSecret), harness: LabHarness{Image: "registry.invalid/harness:1"},
	}
	r, err := runner.startSession(row, p, "one", nil)
	if err != nil {
		t.Fatal(err)
	}
	endBetweenTurns(t, r)
	waitDone(t, r)
	stored, err := q.ListSessionEventsAfter(ctx, sqlc.ListSessionEventsAfterParams{SessionID: id, After: 0, RowLimit: 1000})
	if err != nil || len(stored) == 0 {
		t.Fatalf("first run's events = %d, %v", len(stored), err)
	}
	last, err := q.LastSessionEventSeq(ctx, id)
	if err != nil || last != stored[len(stored)-1].Seq {
		t.Fatalf("last seq = %d, %v; want %d", last, err, stored[len(stored)-1].Seq)
	}

	claimed, err := q.ResumeSession(ctx, id)
	if err != nil || claimed.Status != SessionRunning || len(claimed.Summary) == 0 {
		t.Fatalf("resume an idle session = %+v, %v; want running with its summary kept", claimed, err)
	}
	if _, err := q.ResumeSession(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a second claim = %v, want no rows", err)
	}
	ms, err := q.ListSessionMessages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	r2, sent, err := runner.resumeSession(claimed, p, "two", nil, sessionResume{from: SessionIdle, messages: ms, lastSeq: last})
	if err != nil {
		t.Fatal(err)
	}
	if sent.N != 2 {
		t.Errorf("resumed message n = %d, want 2", sent.N)
	}
	waitUntil(t, "message 2 completed", func() bool {
		ms, err := q.ListSessionMessages(ctx, id)
		return err == nil && len(ms) == 2 && ms[1].CompletedAt.Valid
	})
	r2.requestStop()
	waitDone(t, r2)

	c, err := q.GetSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var s LabRunSummary
	if err := json.Unmarshal(c.Summary, &s); err != nil {
		t.Fatal(err)
	}
	evs, err := q.ListSessionEventsAfter(ctx, sqlc.ListSessionEventsAfterParams{SessionID: id, After: 0, RowLimit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != SessionStopped || s.Prompts != 2 || s.Turns != 2 || s.Events != int64(len(evs)) || len(s.Errors) != 0 {
		t.Errorf("final row status %q summary %+v with %d events stored", c.Status, s, len(evs))
	}
	if len(evs) <= len(stored) || evs[len(stored)].Kind != "hello" {
		t.Errorf("events = %d (first run %d), want the resumed run's after them", len(evs), len(stored))
	}
	for i, e := range evs {
		if e.Seq != int64(i+1) {
			t.Fatalf("event %d has seq %d", i, e.Seq)
		}
	}
	for _, status := range []string{SessionStopped, SessionFailed} {
		if _, err := q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: id, Generation: claimed.Generation, Status: status}); err != nil {
			t.Fatal(err)
		}
		if _, err := q.ResumeSession(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("resume a %s session = %v, want no rows", status, err)
		}
	}
	if _, err := q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: id, Generation: claimed.Generation, Status: SessionInterrupted}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.ResumeSession(ctx, id); err != nil {
		t.Errorf("resume an interrupted session = %v", err)
	}
}

// TestSessionResumeNumbersAfterTheHighestStoredMessage: a gap in the
// stored messages (an insert that was dropped) never makes a resumed message
// reuse an n or a prompt id.
func TestSessionResumeNumbersAfterTheHighestStoredMessage(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	_, row := rig.endIdle(t)
	ms := rig.store.storedMessages()
	gap := ms[0]
	gap.N, gap.PromptID = 3, "conv-"+uuidString(row.ID)+"-3"
	from := sessionResume{from: SessionIdle, messages: []sqlc.SessionMessage{ms[0], gap}, lastSeq: 100}
	row.Status, row.Generation = SessionRunning, rig.store.claim()
	r, sent, err := rig.runner.resumeSession(row, labPlan{
		cfg: LabConfig{Harness: LabHarnessClaude}, env: map[string]string{"ANTHROPIC_API_KEY": convSecret},
		secret: []byte(convSecret), harness: LabHarness{Image: "registry.invalid/harness:1"},
	}, "next", nil, from)
	if err != nil {
		t.Fatal(err)
	}
	if want := "conv-" + r.idStr + "-4"; sent.N != 4 || sent.PromptID != want {
		t.Errorf("resumed message = n %d id %s, want n 4 id %s", sent.N, sent.PromptID, want)
	}
	rig.waitCompleted(t, 2)
	r.requestStop()
	waitDone(t, r)
}

// TestSessionStoresToolInputAndOutput (IMM-2409): a tool call's input
// JSON, output text and their truncated flags are stored on the
// tool_started and tool_finished events as the events endpoint returns them,
// with the credential scrubbed out of both.
func TestSessionStoresToolInputAndOutput(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{}
	rig := newConvRig(t, plan)
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		key := s.spec.Env["ANTHROPIC_API_KEY"]
		s.send(agentEvent("main", plan.next(), &harnessv1.ToolStarted{
			ToolCallId: "t1", Name: "Bash", InputSummary: "ls",
			InputJson: `{"command":"echo ` + key + `"}`, InputTruncated: true,
		}))
		s.send(agentEvent("main", plan.next(), &harnessv1.ToolFinished{
			ToolCallId: "t1", Status: harnessv1.ToolStatus_SUCCEEDED,
			Output: "out " + key + "\nsecond line", OutputTruncated: true,
		}))
		plan.answer(s, promptID)
	}
	r := rig.start(t, "hello")
	rig.waitCompleted(t, 1)
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)

	st := rig.store
	st.mu.Lock()
	defer st.mu.Unlock()
	var started, finished map[string]any
	for _, e := range st.events {
		var m struct {
			AgentEvent map[string]json.RawMessage `json:"agent_event"`
		}
		if err := json.Unmarshal(e.Event, &m); err != nil {
			t.Fatal(err)
		}
		switch e.Kind {
		case "tool_started":
			_ = json.Unmarshal(m.AgentEvent["tool_started"], &started)
		case "tool_finished":
			_ = json.Unmarshal(m.AgentEvent["tool_finished"], &finished)
		}
	}
	if started == nil || finished == nil {
		t.Fatalf("tool events missing: started %v finished %v", started, finished)
	}
	if started["input_json"] != `{"command":"echo [redacted]"}` || started["input_truncated"] != true {
		t.Errorf("tool_started = %v", started)
	}
	if finished["output"] != "out [redacted]\nsecond line" || finished["output_truncated"] != true {
		t.Errorf("tool_finished = %v", finished)
	}
	for _, e := range st.events {
		if strings.Contains(string(e.Event), convSecret) {
			t.Fatalf("event %d leaks the credential: %s", e.Seq, e.Event)
		}
	}
}

func (f *fakeConvStore) GetSessionPermissionMode(context.Context, pgtype.UUID) (sqlc.SessionPermissionMode, error) {
	return sqlc.SessionPermissionMode{}, pgx.ErrNoRows
}

func (f *fakeConvStore) ListProjectPermissionRules(context.Context, pgtype.UUID) ([]sqlc.ProjectPermissionRule, error) {
	return nil, nil
}

func (f *fakeConvStore) ListEffectivePermissionRules(context.Context, pgtype.UUID) ([]sqlc.ListEffectivePermissionRulesRow, error) {
	return nil, nil
}

func (f *fakeConvStore) GetProject(context.Context, pgtype.UUID) (sqlc.Project, error) {
	return sqlc.Project{}, pgx.ErrNoRows
}
