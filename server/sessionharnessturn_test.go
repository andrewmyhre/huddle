package server

import (
	"context"
	"strings"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// harnessTurnRig starts a session and lets its first turn finish, so
// it is idle with a live session the test can speak for.
func harnessTurnRig(t *testing.T) (*convRig, *sessionRun, *sessionPlan, *fakeLabSession) {
	t.Helper()
	plan := &sessionPlan{}
	rig := newConvRig(t, plan)
	r := rig.start(t, "one")
	rig.waitCompleted(t, 1)
	waitStatuses(t, rig, SessionRunning, SessionIdle)
	return rig, r, plan, rig.launcher.all()[0]
}

// waitStatuses is for the rig's setup only: a status that never comes is a
// 30s timeout, not an assertion. Tests assert with barrier and statuses.
func waitStatuses(t *testing.T, rig *convRig, want ...string) {
	t.Helper()
	waitUntil(t, "statuses "+strings.Join(want, ","), func() bool {
		return strings.Join(rig.store.statusList(), ",") == strings.Join(want, ",")
	})
}

// barrier sends evs, then a sentinel Message, and waits until the sentinel
// is stored: the run records events in order, so every event before it has
// been followed by then and the test can assert at once.
func barrier(t *testing.T, rig *convRig, plan *sessionPlan, s *fakeLabSession, text string, evs ...*harnessv1.FromHarness) {
	t.Helper()
	s.send(evs...)
	s.send(agentEvent("main", plan.next(), &harnessv1.Message{Text: text}))
	waitUntil(t, "sentinel "+text, func() bool { return strings.Contains(rig.store.everything(), text) })
}

// statusesAre asserts the statuses written so far. A flush stores a batch's
// events before its status ops, so the barrier's sentinel can be stored a
// moment before the status: the read is retried for up to a second, then
// fails as a plain assertion (never a 30s wait).
func statusesAre(t *testing.T, rig *convRig, why string, want ...string) {
	t.Helper()
	w := strings.Join(want, ",")
	var got string
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if got = strings.Join(rig.store.statusList(), ","); got == w {
			return
		}
	}
	t.Errorf("%s: statuses = %s, want %s", why, got, w)
}

func liveIs(t *testing.T, r *sessionRun, want string) {
	t.Helper()
	if got, _ := r.live(); got != want {
		t.Errorf("live status = %s, want %s", got, want)
	}
}

func ts(id string) *harnessv1.TurnStarted { return &harnessv1.TurnStarted{TurnId: id} }
func tc(id string) *harnessv1.TurnCompleted {
	return &harnessv1.TurnCompleted{TurnId: id, Success: true}
}

// TestHarnessStartedTurnReadsRunning (IMM-2639): a turn the harness starts
// itself, with no message of this run behind it (a background agent
// finished), stores running while it runs and idle when it ends, and a
// message sent afterwards still gets its own turn's reply.
func TestHarnessStartedTurnReadsRunning(t *testing.T) {
	t.Parallel()
	rig, r, plan, s := harnessTurnRig(t)
	barrier(t, rig, plan, s, "s1", agentEvent("main", plan.next(), ts("turn-bg")))
	statusesAre(t, rig, "harness turn started", "running", "idle", "running")
	liveIs(t, r, SessionRunning)
	barrier(t, rig, plan, s, "s2", agentEvent("main", plan.next(), tc("turn-bg")))
	statusesAre(t, rig, "harness turn over", "running", "idle", "running", "idle")
	liveIs(t, r, SessionIdle)

	if _, err := r.sendPrompt(context.Background(), "two", "u1", nil); err != nil {
		t.Fatal(err)
	}
	rig.waitCompleted(t, 2)
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	if c := rig.store.complete[1]; c.N != 2 || c.Reply != "answer 2" || c.TurnID != "turn-2" || !c.Success.Bool {
		t.Errorf("second message completion = n %d turn %q reply %q ok %v; want its own turn-2 and answer 2", c.N, c.TurnID, c.Reply, c.Success.Bool)
	}
	if c := rig.store.complete[0]; c.N != 1 || c.TurnID != "turn-1" {
		t.Errorf("first message completion = n %d turn %q, want n 1 turn-1", c.N, c.TurnID)
	}
}

// TestHarnessStartedTurnWithMessageInFlight: a message accepted while the
// harness's own turn runs does not end it early. The session stays
// running until both turns are over.
func TestHarnessStartedTurnWithMessageInFlight(t *testing.T) {
	t.Parallel()
	rig, r, plan, s := harnessTurnRig(t)
	barrier(t, rig, plan, s, "s1", agentEvent("main", plan.next(), ts("turn-bg")))
	if _, err := r.sendPrompt(context.Background(), "two", "u1", nil); err != nil {
		t.Fatal(err)
	}
	rig.waitCompleted(t, 2)
	barrier(t, rig, plan, s, "s2")
	// The message's turn is over; the harness's is not.
	liveIs(t, r, SessionRunning)
	statusesAre(t, rig, "message done, harness turn open", "running", "idle", "running")
	barrier(t, rig, plan, s, "s3", agentEvent("main", plan.next(), tc("turn-bg")))
	statusesAre(t, rig, "both over", "running", "idle", "running", "idle")
	liveIs(t, r, SessionIdle)
}

// TestHarnessTurnEndsWhileMessageOpen: the harness's turn ending while a
// message's turn is open leaves the session running; the message's own
// completion ends it.
func TestHarnessTurnEndsWhileMessageOpen(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{hang: map[int]bool{2: true}}
	rig := newConvRig(t, plan)
	r := rig.start(t, "one")
	rig.waitCompleted(t, 1)
	waitStatuses(t, rig, SessionRunning, SessionIdle)
	s := rig.launcher.all()[0]
	barrier(t, rig, plan, s, "s1", agentEvent("main", plan.next(), ts("turn-bg")))
	p2, err := r.sendPrompt(context.Background(), "two", "u1", nil)
	if err != nil {
		t.Fatal(err)
	}
	barrier(t, rig, plan, s, "s2", agentEvent("main", plan.next(), tc("turn-bg")))
	liveIs(t, r, SessionRunning)
	statusesAre(t, rig, "harness turn over, message open", "running", "idle", "running")
	barrier(t, rig, plan, s, "s3",
		agentEvent("main", plan.next(), &harnessv1.TurnStarted{TurnId: "turn-2", PromptId: p2.PromptID}),
		agentEvent("main", plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-2", PromptId: p2.PromptID, Success: true}))
	rig.waitCompleted(t, 2)
	barrier(t, rig, plan, s, "s4")
	statusesAre(t, rig, "message over", "running", "idle", "running", "idle")
}

// TestPromptedTurnsStoreNoHarnessTurn: a turn that answers a message, or an
// unprompted one inside a message's turn, is not a harness-started turn: no
// second running is stored.
func TestPromptedTurnsStoreNoHarnessTurn(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{}
	rig := newConvRig(t, plan)
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		s.send(
			agentEvent("main", plan.next(), ts("turn-u")),
			agentEvent("main", plan.next(), tc("turn-u")),
			agentEvent("main", plan.next(), &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: promptID}),
			agentEvent("main", plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: promptID, Success: true}),
		)
	}
	r := rig.start(t, "one")
	rig.waitCompleted(t, 1)
	barrier(t, rig, plan, rig.launcher.all()[0], "s1")
	statusesAre(t, rig, "prompted turns", "running", "idle")
	liveIs(t, r, SessionIdle)
}

// TestHarnessTurnIgnoresOtherTurns: only the completion of the tracked turn
// ends it, and a TurnStarted naming an answered message is no harness turn.
func TestHarnessTurnIgnoresOtherTurns(t *testing.T) {
	t.Parallel()
	rig, r, plan, s := harnessTurnRig(t)
	barrier(t, rig, plan, s, "s1", agentEvent("main", plan.next(),
		&harnessv1.TurnStarted{TurnId: "turn-late", PromptId: "conv-" + r.idStr + "-1"}))
	liveIs(t, r, SessionIdle)
	statusesAre(t, rig, "turn naming an answered message", "running", "idle")
	barrier(t, rig, plan, s, "s2", agentEvent("main", plan.next(), ts("turn-bg")),
		agentEvent("main", plan.next(), tc("turn-other")))
	liveIs(t, r, SessionRunning)
	statusesAre(t, rig, "another turn's completion", "running", "idle", "running")
}

// TestHarnessTurnNeedsAnID: a TurnStarted with no turn id cannot be matched
// by a completion, so it is not tracked and the session is not left
// running for ever.
func TestHarnessTurnNeedsAnID(t *testing.T) {
	t.Parallel()
	rig, r, plan, s := harnessTurnRig(t)
	barrier(t, rig, plan, s, "s1", agentEvent("main", plan.next(), &harnessv1.TurnStarted{}))
	liveIs(t, r, SessionIdle)
	statusesAre(t, rig, "no turn id", "running", "idle")
}

// TestHarnessTurnNewerReplaces: a lost TurnCompleted must not leave the
// session running for ever (nothing times it out since IMM-2638). A
// newer root turn replaces the tracked one: the older one's completion does
// not end it, the newest's does.
func TestHarnessTurnNewerReplaces(t *testing.T) {
	t.Parallel()
	rig, r, plan, s := harnessTurnRig(t)
	barrier(t, rig, plan, s, "s1", agentEvent("main", plan.next(), ts("turn-a")))
	barrier(t, rig, plan, s, "s2", agentEvent("main", plan.next(), ts("turn-b")),
		agentEvent("main", plan.next(), tc("turn-a")))
	liveIs(t, r, SessionRunning)
	statusesAre(t, rig, "turn-a's completion while turn-b runs", "running", "idle", "running")
	barrier(t, rig, plan, s, "s3", agentEvent("main", plan.next(), tc("turn-b")))
	liveIs(t, r, SessionIdle)
	statusesAre(t, rig, "turn-b over", "running", "idle", "running", "idle")
}

// TestHarnessTurnClearedByHello: a harness that says Hello again (a
// reconnect) lost its turn, so a tracked harness turn ends.
func TestHarnessTurnClearedByHello(t *testing.T) {
	t.Parallel()
	rig, r, plan, s := harnessTurnRig(t)
	barrier(t, rig, plan, s, "s1", agentEvent("main", plan.next(), ts("turn-a")))
	liveIs(t, r, SessionRunning)
	barrier(t, rig, plan, s, "s2", &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Hello{
		Hello: &harnessv1.Hello{HarnessId: "h", HarnessKind: LabHarnessClaude, HarnessVersion: "1"}}})
	liveIs(t, r, SessionIdle)
	statusesAre(t, rig, "after a second Hello", "running", "idle", "running", "idle")
}

// TestHarnessTurnRootOnly: a sub-agent's TurnStarted is not a harness turn.
func TestHarnessTurnRootOnly(t *testing.T) {
	t.Parallel()
	rig, r, plan, s := harnessTurnRig(t)
	barrier(t, rig, plan, s, "s1",
		agentEvent("sub", plan.next(), &harnessv1.AgentStarted{ParentAgentId: "main", Name: "helper"}),
		agentEvent("sub", plan.next(), ts("turn-sub")))
	liveIs(t, r, SessionIdle)
	statusesAre(t, rig, "a sub-agent's turn", "running", "idle")
}
