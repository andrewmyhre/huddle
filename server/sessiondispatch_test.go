package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests cover the server's dispatch handler (IMM-2653, child B of
// IMM-2650) over the run loop and fake harnesses: the request, the caps, the
// wait and the result. What the API builds for a child (rights, image, mode)
// is in sessiondispatchapi_test.go.

// RespondDispatch records the result a run sent its harness.
func (s *fakeLabSession) RespondDispatch(_ context.Context, r *harnessv1.DispatchResult) error {
	s.mu.Lock()
	hook := s.onDispatch
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dispatched = append(s.dispatched, r)
	return nil
}

func (s *fakeLabSession) dispatchResult(id string) *harnessv1.DispatchResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.dispatched {
		if r.GetRequestId() == id {
			return r
		}
	}
	return nil
}

// waitResult waits for the result of request id and returns it.
func (s *fakeLabSession) waitResult(t *testing.T, id string) *harnessv1.DispatchResult {
	t.Helper()
	var r *harnessv1.DispatchResult
	waitUntil(t, "the dispatch result of "+id, func() bool { r = s.dispatchResult(id); return r != nil })
	return r
}

// refusedWithout waits for the result of request id while no more than
// maxLaunches children have been launched: a request that was let through
// when it should have been refused fails here as an assertion, not by
// waiting for an answer that never comes.
func (rig *dispatchRig) refusedWithout(t *testing.T, s *fakeLabSession, id string, maxLaunches int) *harnessv1.DispatchResult {
	t.Helper()
	waitUntil(t, "the refusal of "+id+" or a launch past the cap", func() bool {
		return s.dispatchResult(id) != nil || rig.requestCount() > maxLaunches
	})
	if n := rig.requestCount(); n > maxLaunches {
		t.Fatalf("%d children launched, want at most %d: request %s was let through", n, maxLaunches, id)
	}
	return s.dispatchResult(id)
}

// anyResult reports whether any dispatch result was sent.
func (s *fakeLabSession) anyResult() bool { return s.resultCount() > 0 }

func (s *fakeLabSession) resultCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.dispatched)
}

// noResult fails if request id has a result.
func (s *fakeLabSession) noResult(t *testing.T, id string) {
	t.Helper()
	if r := s.dispatchResult(id); r != nil {
		t.Fatalf("request %s was answered already: %+v", id, r)
	}
}

// dispatchRig is a convRig whose runner starts dispatched children through
// the rig, with scripted children.
type dispatchRig struct {
	*convRig
	plan *sessionPlan
	mu   sync.Mutex
	reqs []*harnessv1.DispatchRequested
	// script answers a child's prompt by its session id; none: the child
	// answers "child reply".
	script map[string]func(s *fakeLabSession, promptID string)
	// launchErr, when set, refuses every child's launch; gate, when set,
	// holds each launch until it closes.
	launchErr error
	gate      chan struct{}
	gateOpen  bool
	// holdAfter, when set, holds each launch after its child is registered,
	// before the launcher returns: the child is live and the dispatch has
	// not yet released its place.
	holdAfter chan struct{}

	// behavior is how a child's session answers its prompt; children are the
	// runs launched.
	behavior func(s *fakeLabSession, promptID string)
	children []*sessionRun
	// noReport leaves children silent about their worktree, as a killed one is.
	noReport bool
	// provider is the provider children run on (the zero one: no limit).
	provider sqlc.Provider
}

func newDispatchRig(t *testing.T) *dispatchRig {
	t.Helper()
	plan := &sessionPlan{}
	rig := &dispatchRig{convRig: newConvRig(t, plan), plan: plan, script: map[string]func(*fakeLabSession, string){}}
	rig.behavior = rig.reply("child reply")
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		rig.mu.Lock()
		f := rig.script[s.spec.SessionID]
		rig.mu.Unlock()
		if f != nil {
			f(s, promptID)
		}
	}
	rig.runner.launchChild = rig.launch
	// The rig's harness is a new one: it says dispatch_background_default
	// (IMM-3103). A test of an old harness clears it before the parent starts.
	rig.launcher.caps = &harnessv1.Capabilities{DispatchBackgroundDefault: true}
	return rig
}

// launch is the rig's childLauncher: it starts a child of parent in the
// parent's project, as dispatchChild does (the parent link, a depth one
// below the parent's, a single-reply run), scripted by behavior.
func (rig *dispatchRig) launch(_ context.Context, parent *sessionRun, req *harnessv1.DispatchRequested) (*sessionRun, error) {
	rig.mu.Lock()
	rig.reqs = append(rig.reqs, req)
	fail, gate, behavior, holdAfter := rig.launchErr, rig.gate, rig.behavior, rig.holdAfter
	rig.mu.Unlock()
	if gate != nil {
		<-gate
	}
	if fail != nil {
		return nil, fail
	}
	id, err := newUUID()
	if err != nil {
		return nil, err
	}
	var project pgtype.UUID
	if err := project.Scan(parent.projectID); err != nil {
		return nil, err
	}
	rig.scriptFor(uuidString(id), rig.withRemovedReport(behavior))
	p := labPlan{
		cfg:      LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		provider: rig.provider,
		env:      map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:   []byte(convSecret),
		harness:  LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
	}
	row := sqlc.Session{ID: id, ProjectID: project, Status: SessionRunning, Generation: 1, SingleReply: true,
		ParentSessionID: parent.id, Depth: parent.depth + 1,
		ParentToolCallID: pgtype.Text{String: req.GetToolCallId(), Valid: req.GetToolCallId() != ""}}
	c, err := rig.runner.startSession(row, p, req.GetPrompt(), nil)
	if err == nil {
		rig.mu.Lock()
		rig.children = append(rig.children, c)
		rig.mu.Unlock()
		if holdAfter != nil {
			<-holdAfter
		}
	}
	return c, err
}

// withRemovedReport makes a scripted child report, after its behaviour, that
// its worktree was removed (or shared), as a harness that cleaned up does
// (IMM-2656); without it every child would look killed.
func (rig *dispatchRig) withRemovedReport(f func(*fakeLabSession, string)) func(*fakeLabSession, string) {
	return func(s *fakeLabSession, promptID string) {
		f(s, promptID)
		rig.mu.Lock()
		silent := rig.noReport
		rig.mu.Unlock()
		if !silent {
			s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_WorktreeReport{WorktreeReport: &harnessv1.WorktreeReport{State: "removed"}}})
		}
	}
}

// openGate lets the held launches go; it is safe to call twice.
func (rig *dispatchRig) openGate() {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	if rig.gate != nil && !rig.gateOpen {
		rig.gateOpen = true
		close(rig.gate)
	}
}

// releaseGateOnCleanup opens the gate when the test ends, so a failed
// assertion does not leave launches held for the runner's shutdown wait.
func (rig *dispatchRig) releaseGateOnCleanup(t *testing.T) { t.Cleanup(rig.openGate) }

// scriptFor sets how the session of session id answers its prompt.
func (rig *dispatchRig) scriptFor(id string, f func(s *fakeLabSession, promptID string)) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.script[id] = f
}

// requestCount is how many requests reached the launcher.
func (rig *dispatchRig) requestCount() int {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return len(rig.reqs)
}

// reply answers a prompt with text and a successful turn.
func (rig *dispatchRig) reply(text string) func(*fakeLabSession, string) {
	return func(s *fakeLabSession, promptID string) {
		turn := "turn-" + promptID
		s.send(agentEvent("main", rig.plan.next(), &harnessv1.TurnStarted{TurnId: turn, PromptId: promptID}),
			agentEvent("main", rig.plan.next(), &harnessv1.Message{Text: text}),
			agentEvent("main", rig.plan.next(), &harnessv1.TurnCompleted{TurnId: turn, PromptId: promptID, Success: true}))
	}
}

// failTurn ends a prompt's turn failed with msg.
func (rig *dispatchRig) failTurn(msg string) func(*fakeLabSession, string) {
	return func(s *fakeLabSession, promptID string) {
		turn := "turn-" + promptID
		s.send(agentEvent("main", rig.plan.next(), &harnessv1.TurnStarted{TurnId: turn, PromptId: promptID}),
			agentEvent("main", rig.plan.next(), &harnessv1.TurnCompleted{TurnId: turn, PromptId: promptID, Error: msg}))
	}
}

// hang leaves a prompt's turn open for good.
func (rig *dispatchRig) hang() func(*fakeLabSession, string) {
	return func(s *fakeLabSession, promptID string) {
		s.send(agentEvent("main", rig.plan.next(), &harnessv1.TurnStarted{TurnId: "turn-" + promptID, PromptId: promptID}))
	}
}

// parentRun starts a root session whose turn stays open (the model is
// waiting on its dispatch tool) and returns it with its harness session.
func (rig *dispatchRig) parentRun(t *testing.T) (*sessionRun, *fakeLabSession) {
	t.Helper()
	// The first session started is the parent: its session answers
	// nothing, so its turn is open, as it is while its tool waits.
	r := rig.start(t, "parent task")
	rig.scriptFor(r.idStr, rig.hang())
	rig.hello(t, r)
	return r, rig.sessionOf(t, r)
}

// sendDispatch sends a blocking DispatchRequested (background false) from s's
// harness. Since IMM-3103 an unset background is the server's to decide.
func sendDispatch(s *fakeLabSession, id, prompt string) {
	no := false
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchRequested{
		DispatchRequested: &harnessv1.DispatchRequested{RequestId: id, ToolCallId: "tool-" + id, Prompt: prompt, AgentType: "researcher", Background: &no}}})
}

// sendDispatchUnset sends a DispatchRequested that leaves background unset.
func sendDispatchUnset(s *fakeLabSession, id, prompt string) {
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchRequested{
		DispatchRequested: &harnessv1.DispatchRequested{RequestId: id, ToolCallId: "tool-" + id, Prompt: prompt, AgentType: "researcher"}}})
}

// TestDispatchAnswersWithTheChildsReply: a request starts a child of the
// parent with the request's prompt, and the parent's harness gets the
// child's last message as the result, with the request id echoed and no
// error. The request is not stored in the parent's event log.
// Kills: dropping `res.Text = first.reply` leaves Text empty (assertion).
func TestDispatchAnswersWithTheChildsReply(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	parent, ps := rig.parentRun(t)
	rig.setBehavior(rig.reply("the child found 3 bugs"))

	sendDispatch(ps, "d1", "look for bugs")
	res := ps.waitResult(t, "d1")
	if res.GetText() != "the child found 3 bugs" || res.GetError() != "" {
		t.Fatalf("result = %+v, want the child's reply and no error", res)
	}
	if got := rig.children[0]; got.parentID != parent.idStr || got.depth != 1 {
		t.Errorf("child parent %q depth %d, want %q and 1", got.parentID, got.depth, parent.idStr)
	}
	if got := rig.sessionOf(t, rig.children[0]).promptList(); len(got) != 1 || !strings.HasSuffix(got[0], "|look for bugs") {
		t.Errorf("the child was sent %v, want the request's prompt", got)
	}
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	for _, e := range rig.store.events {
		if e.Kind == "unknown" {
			t.Errorf("an event of kind unknown was stored: %s", e.Event)
		}
	}
}

// TestDispatchChildFailureIsAnErrorResult: a child whose turn fails, whose
// pod runs out of memory, or whose launch is refused answers an error
// result, and the parent's run is untouched: still in flight, not failed.
// Kills: dropping the OOM case gives the generic "failed" text (assertion);
// dropping the turnError case gives "ended without a reply" (assertion).
func TestDispatchChildFailureIsAnErrorResult(t *testing.T) {
	t.Parallel()
	t.Run("turn failed", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		parent, ps := rig.parentRun(t)
		rig.setBehavior(rig.failTurn("the provider kept failing"))
		sendDispatch(ps, "d1", "work")
		res := ps.waitResult(t, "d1")
		if res.GetText() != "" || !strings.Contains(res.GetError(), "turn failed: the provider kept failing") {
			t.Fatalf("result = %+v, want an error naming the failed turn", res)
		}
		assertParentUntouched(t, parent)
	})
	t.Run("out of memory", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		parent, ps := rig.parentRun(t)
		rig.setBehavior(func(s *fakeLabSession, promptID string) {
			// The pod is killed mid-turn, as the kernel does: the exit
			// status says OOMKilled and the stream ends.
			s.mu.Lock()
			s.exitErr = errors.New("kube: harness pod failed: OOMKilled exit 137")
			s.mu.Unlock()
			s.end(nil)
		})
		sendDispatch(ps, "d1", "build everything")
		res := ps.waitResult(t, "d1")
		if !strings.HasPrefix(res.GetError(), "the sub-agent ran out of memory and was killed") || !strings.Contains(res.GetError(), "Your own pod was not affected") || res.GetText() != "" {
			t.Fatalf("result = %+v, want an out of memory error", res)
		}
		assertParentUntouched(t, parent)
	})
	t.Run("refused launch", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		parent, ps := rig.parentRun(t)
		rig.mu.Lock()
		rig.launchErr = errors.New("pods \"x\" is forbidden: exceeded quota")
		rig.mu.Unlock()
		sendDispatch(ps, "d1", "work")
		res := ps.waitResult(t, "d1")
		if !strings.Contains(res.GetError(), "could not be started") || !strings.Contains(res.GetError(), "exceeded quota") {
			t.Fatalf("result = %+v, want the refusal named", res)
		}
		assertParentUntouched(t, parent)
	})
	t.Run("child pod never starts", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		parent, ps := rig.parentRun(t)
		// A quota refusal is waited out and retried (IMM-2438), so the
		// child fails only once its bound (IMM-2657) is spent.
		rig.runner.quotaBackoff, rig.runner.quotaBackoffMax, rig.runner.childQuotaWait = time.Millisecond, 2*time.Millisecond, 40*time.Millisecond
		rig.launcher.mu.Lock()
		rig.launcher.err = errors.New("kube: pods is forbidden: exceeded quota")
		rig.launcher.mu.Unlock()
		sendDispatch(ps, "d1", "work")
		res := ps.waitResult(t, "d1")
		if !strings.Contains(res.GetError(), "sub-agent failed") || !strings.Contains(res.GetError(), "exceeded quota") {
			t.Fatalf("result = %+v, want the launch failure", res)
		}
		assertParentUntouched(t, parent)
	})
	t.Run("empty prompt", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		_, ps := rig.parentRun(t)
		sendDispatch(ps, "d1", "  ")
		res := ps.waitResult(t, "d1")
		if !strings.Contains(res.GetError(), "prompt is empty") || rig.requestCount() != 0 {
			t.Fatalf("result = %+v with %d launches, want a refusal before any launch", res, rig.requestCount())
		}
	})
	t.Run("no launcher", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		_, ps := rig.parentRun(t)
		rig.runner.launchChild = nil
		sendDispatch(ps, "d1", "work")
		res := ps.waitResult(t, "d1")
		if !strings.Contains(res.GetError(), "cannot start sub-agents") {
			t.Fatalf("result = %+v, want a refusal", res)
		}
	})
}

// assertParentUntouched fails if the parent's run ended or noted an error: a
// child's failure is the child's.
func assertParentUntouched(t *testing.T, parent *sessionRun) {
	t.Helper()
	select {
	case <-parent.finished:
		t.Fatal("the parent's run ended with its child's failure")
	default:
	}
	parent.mu.Lock()
	defer parent.mu.Unlock()
	if n := len(parent.counter.s.Errors); n != 0 || parent.fatal {
		t.Errorf("the parent noted %d errors (fatal %v): %v", n, parent.fatal, parent.counter.s.Errors)
	}
}

// hangChildren makes every child's turn stay open.
func (rig *dispatchRig) hangChildren() { rig.setBehavior(rig.hang()) }

// setBehavior sets how the children launched from now on answer.
func (rig *dispatchRig) setBehavior(f func(*fakeLabSession, string)) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.behavior = f
}

// TestDispatchFanOutCap: a session may have 5 children live; the 6th
// request is refused at once, naming the cap, while the five run, and a
// finished child makes room.
// Kills: `>=` to `>` in the fan-out check lets a sixth child launch (the
// sixth result never comes, a timeout, and requestCount is 6: assertion);
// dropping the check lets every request launch (assertion on the count).
func TestDispatchFanOutCap(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	_, ps := rig.parentRun(t)
	rig.hangChildren()
	for i := 1; i <= 5; i++ {
		sendDispatch(ps, fmt.Sprintf("d%d", i), "work")
	}
	waitUntil(t, "five children launched", func() bool {
		if rig.requestCount() == 5 {
			return true
		}
		ps.mu.Lock()
		defer ps.mu.Unlock()
		if len(ps.dispatched) > 0 {
			t.Fatalf("a request was answered early: %+v (launches %d)", ps.dispatched, rig.requestCount())
		}
		return false
	})
	sendDispatch(ps, "d6", "one more")
	res := rig.refusedWithout(t, ps, "d6", 5)
	if !strings.Contains(res.GetError(), "5 sub-agents of this session are already running") {
		t.Fatalf("the sixth result = %+v, want a fan-out refusal", res)
	}
	if n := rig.requestCount(); n != 5 {
		t.Fatalf("%d children launched, want 5", n)
	}
	for i := 1; i <= 5; i++ {
		ps.noResult(t, fmt.Sprintf("d%d", i))
	}
	// One child ends: a place is free again.
	rig.mu.Lock()
	first := rig.children[0]
	rig.mu.Unlock()
	first.requestStop()
	finishedWithin(t, "the first child", first)
	sendDispatch(ps, "d7", "again")
	waitUntil(t, "the seventh launched", func() bool { return rig.requestCount() == 6 })
}

// TestDispatchFanOutIsExactUnderRace: eight requests that reach the check at
// once, each held in its launch until all have passed it, launch exactly
// five children: the places taken but not yet registered count.
// Kills: dropping the reservation count (c.reserved.byParent) lets all eight
// through, since none is registered while the launches are held (assertion
// on the launch count).
func TestDispatchFanOutIsExactUnderRace(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	_, ps := rig.parentRun(t)
	rig.hangChildren()
	rig.mu.Lock()
	rig.gate = make(chan struct{})
	rig.mu.Unlock()
	rig.releaseGateOnCleanup(t)
	for i := 1; i <= 8; i++ {
		sendDispatch(ps, fmt.Sprintf("d%d", i), "work")
	}
	// The three that lost the race are answered while the five are held.
	waitUntil(t, "three refusals, or a sixth launch", func() bool {
		n := 0
		for i := 1; i <= 8; i++ {
			if ps.dispatchResult(fmt.Sprintf("d%d", i)) != nil {
				n++
			}
		}
		return n == 3 || rig.requestCount() > 5
	})
	if n := rig.requestCount(); n > 5 {
		t.Fatalf("%d launches for eight racing requests, want 5: the places taken but not yet registered were not counted", n)
	}
	rig.openGate()
	waitUntil(t, "five children", func() bool {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		return len(rig.children) == 5
	})
	if n := rig.requestCount(); n != 5 {
		t.Fatalf("%d launches for eight racing requests, want 5", n)
	}
}

// TestDispatchDepthCap: a session two levels below the root cannot
// dispatch; one at depth 1 can. Nothing is launched for the refused one.
// Kills: `>=` to `>` lets a depth-2 session dispatch (assertion: its
// request reaches the launcher); dropping the check likewise.
func TestDispatchDepthCap(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.hangChildren()
	for _, depth := range []int16{1, 2} {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		row := sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1, Depth: depth}
		p := labPlan{cfg: LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
			env: map[string]string{"ANTHROPIC_API_KEY": convSecret}, secret: []byte(convSecret),
			harness: LabHarness{Image: "registry.invalid/harness:1"}}
		r, err := rig.runner.startSession(row, p, "task", nil)
		if err != nil {
			t.Fatal(err)
		}
		rig.hello(t, r)
		s := rig.sessionOf(t, r)
		before := rig.requestCount()
		sendDispatch(s, "d", "work")
		if depth == 1 {
			waitUntil(t, "a depth 1 session's request launched", func() bool { return rig.requestCount() == before+1 })
			continue
		}
		res := rig.refusedWithout(t, s, "d", before)
		if res == nil || !strings.Contains(res.GetError(), "2 levels below") || rig.requestCount() != before {
			t.Fatalf("depth 2: result %+v, launches %d to %d; want a refusal and no launch", res, before, rig.requestCount())
		}
	}
}

// TestDispatchPerProjectCap: with the cap at 3 children in a project, three
// children of two parents fill it and the next request of either parent is
// refused, naming the project; a session of another project is not
// affected by them.
// Kills: dropping the project count lets the fourth through (assertion);
// counting every session of the project instead of its children
// refuses the other project's... no: it refuses early (the roots count), so
// the third child is refused (assertion on the launch count).
func TestDispatchPerProjectCap(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.runner.dispatchLimits = dispatchLimits{perProject: 3}
	rig.hangChildren()
	_, ps1 := rig.parentRun(t)
	// A second root of the same project.
	r2 := rig.start(t, "second parent")
	rig.scriptFor(r2.idStr, rig.hang())
	rig.hello(t, r2)
	ps2 := rig.sessionOf(t, r2)
	sendDispatch(ps1, "a1", "work")
	sendDispatch(ps1, "a2", "work")
	sendDispatch(ps2, "b1", "work")
	waitUntil(t, "three children, or a result", func() bool {
		return rig.requestCount() >= 3 || ps1.anyResult() || ps2.anyResult()
	})
	if n := rig.requestCount(); n != 3 || ps1.anyResult() || ps2.anyResult() {
		t.Fatalf("%d launches and a result among the first three requests, want exactly 3 launches and no result", n)
	}
	sendDispatch(ps2, "b2", "work")
	res := rig.refusedWithout(t, ps2, "b2", 3)
	if res == nil || !strings.Contains(res.GetError(), "the project already has 3 sub-agents running") {
		t.Fatalf("result = %+v, want a project cap refusal", res)
	}
	sendDispatch(ps1, "a3", "work")
	if res := rig.refusedWithout(t, ps1, "a3", 3); res == nil || !strings.Contains(res.GetError(), "the project already has 3") {
		t.Fatalf("result = %+v, want the same refusal for the other parent", res)
	}
	if n := rig.requestCount(); n != 3 {
		t.Fatalf("%d launches, want 3", n)
	}
	// Another project's session is not counted against this one.
	other, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	row := sqlc.Session{ID: other, ProjectID: mustUUIDNoT(uuidString(mustProject(t))), Status: SessionRunning, Generation: 1}
	p := labPlan{cfg: LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env: map[string]string{"ANTHROPIC_API_KEY": convSecret}, secret: []byte(convSecret),
		harness: LabHarness{Image: "registry.invalid/harness:1"}}
	r3, err := rig.runner.startSession(row, p, "task", nil)
	if err != nil {
		t.Fatal(err)
	}
	rig.hello(t, r3)
	sendDispatch(rig.sessionOf(t, r3), "c1", "work")
	waitUntil(t, "the other project's child launched", func() bool { return rig.requestCount() == 4 })
}

func mustProject(t *testing.T) pgtype.UUID {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestDispatchWaitEndsOnTheRunsOwnStop: a session that is itself a
// child answers its own dispatch when it is stopped, without waiting for its
// grandchild: the grandchild's harness is held in Stop, so the wait must
// not depend on it. The result names the stop, not the end of the run.
// Kills: removing `case <-r.stopReq` from the wait leaves it to the run's
// context, which ends only after the held grandchild is given up on, so the
// result says "ended before" (assertion on the text; the stop timeout is
// shortened so this is not a timeout).
func TestDispatchWaitEndsOnTheRunsOwnStop(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.runner.stopTimeout = 50 * time.Millisecond
	rig.hangChildren()
	_, ps := rig.parentRun(t)
	sendDispatch(ps, "d1", "work")
	waitUntil(t, "a child", func() bool { rig.mu.Lock(); defer rig.mu.Unlock(); return len(rig.children) == 1 })
	rig.mu.Lock()
	child := rig.children[0]
	rig.mu.Unlock()
	rig.hello(t, child)
	cs := rig.sessionOf(t, child)
	// The child dispatches to a grandchild whose harness will not stop.
	hold := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-hold:
		default:
			close(hold)
		}
	})
	rig.launcher.mu.Lock()
	rig.launcher.holdStop = hold
	rig.launcher.mu.Unlock()
	sendDispatch(cs, "g1", "grandwork")
	waitUntil(t, "a grandchild", func() bool { rig.mu.Lock(); defer rig.mu.Unlock(); return len(rig.children) == 2 })
	rig.mu.Lock()
	grand := rig.children[1]
	rig.mu.Unlock()
	rig.hello(t, grand)
	cs.noResult(t, "g1")

	if !child.requestStop() {
		t.Fatal("the child's stop was refused")
	}
	res := cs.waitResult(t, "g1")
	if !strings.Contains(res.GetError(), "was stopped before the sub-agent finished") {
		t.Fatalf("result = %+v, want the session's own stop named", res)
	}
	select {
	case <-grand.finished:
		t.Fatal("the grandchild finished: its stop was supposed to be held")
	default:
	}
	close(hold)
}

// TestDispatchResultToAnEndedHarnessIsHarmless: a child that outlives its
// parent's harness (the parent's run ended while the child worked) delivers
// to nobody and nothing breaks: the run finishes and the child is stopped
// by the cascade.
func TestDispatchIsRefusedOnceTheParentEnded(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.hangChildren()
	parent, ps := rig.parentRun(t)
	parent.mu.Lock()
	parent.childrenClosed = true
	parent.mu.Unlock()
	sendDispatch(ps, "d1", "work")
	res := ps.waitResult(t, "d1")
	if !strings.Contains(res.GetError(), "has ended") || rig.requestCount() != 0 {
		t.Fatalf("result = %+v with %d launches, want a refusal before any launch", res, rig.requestCount())
	}
}

// TestDispatchDuplicateRequestIdIsServedOnce: a harness that resends a
// request still pending (a reconnect) does not start a second child.
// Kills: dropping the dispatching check launches two (assertion).
func TestDispatchDuplicateRequestIdIsServedOnce(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.hangChildren()
	_, ps := rig.parentRun(t)
	sendDispatch(ps, "d1", "work")
	waitUntil(t, "a child", func() bool { return rig.requestCount() == 1 })
	sendDispatch(ps, "d1", "work")
	// A request after it, which must be reached before the duplicate could
	// have been: events are handled in order.
	sendDispatch(ps, "d2", "other")
	waitUntil(t, "the second request", func() bool { return rig.requestCount() >= 2 })
	// The window an extra launch would need: a duplicate that was served is
	// launched on its own goroutine at once, so a poll would return before
	// it showed.
	time.Sleep(loadFactor * 150 * time.Millisecond)
	if rig.requestCount() != 2 {
		t.Fatalf("%d launches, want 2 (d1 once, d2 once)", rig.requestCount())
	}
}

// TestDispatchProjectCapIsExactUnderRace: with the cap at 3, five requests
// from two parents held in their launches pass the check three at most:
// places taken but not yet registered count against the project.
// Kills: dropping the project's reservation count (c.reserved.byProject) lets
// all five through while none is registered (assertion on the launch count).
func TestDispatchProjectCapIsExactUnderRace(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.runner.dispatchLimits = dispatchLimits{perProject: 3}
	rig.hangChildren()
	_, ps1 := rig.parentRun(t)
	r2 := rig.start(t, "second parent")
	rig.scriptFor(r2.idStr, rig.hang())
	rig.hello(t, r2)
	ps2 := rig.sessionOf(t, r2)
	rig.mu.Lock()
	rig.gate = make(chan struct{})
	rig.mu.Unlock()
	rig.releaseGateOnCleanup(t)
	for _, id := range []string{"a1", "a2"} {
		sendDispatch(ps1, id, "work")
	}
	for _, id := range []string{"b1", "b2", "b3"} {
		sendDispatch(ps2, id, "work")
	}
	// The first refusal ends the wait, or a launch past the cap: a poll for
	// both refusals could not report a mutant that lets one through.
	waitUntil(t, "a refusal, or a fourth launch", func() bool {
		return ps1.anyResult() || ps2.anyResult() || rig.requestCount() > 3
	})
	waitUntil(t, "the five requests to be decided", func() bool {
		return rig.requestCount()+ps1.resultCount()+ps2.resultCount() >= 5
	})
	if n, refused := rig.requestCount(), ps1.resultCount()+ps2.resultCount(); n != 3 || refused != 2 {
		t.Fatalf("%d launches and %d refusals for five racing requests with a cap of 3, want 3 and 2", n, refused)
	}
	rig.openGate()
}

// TestDispatchRegisteredChildIsCountedOnce: a child that is registered but
// whose launch has not returned counts once, not as a live run and again as
// its reservation. With the cap at 5, four such children leave room for a
// fifth.
// Kills: removing the take of the reservation as the child registers
// (takeReservationLocked) counts each child twice, so the fifth request is
// refused (assertion on the launch count).
func TestDispatchRegisteredChildIsCountedOnce(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.hangChildren()
	_, ps := rig.parentRun(t)
	rig.mu.Lock()
	rig.holdAfter = make(chan struct{})
	rig.mu.Unlock()
	t.Cleanup(func() {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		close(rig.holdAfter)
	})
	for i := 1; i <= 4; i++ {
		sendDispatch(ps, fmt.Sprintf("d%d", i), "work")
	}
	waitUntil(t, "four registered children", func() bool {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		return len(rig.children) == 4
	})
	sendDispatch(ps, "d5", "work")
	waitUntil(t, "the fifth launch or its refusal", func() bool { return rig.requestCount() >= 5 || ps.dispatchResult("d5") != nil })
	if n := rig.requestCount(); n != 5 {
		t.Fatalf("%d launches, want 5: the fifth was refused with four children live (%+v)", n, ps.dispatchResult("d5"))
	}
}

// TestDispatchAtConcurrencyLimitOneBothComplete: with the provider's limit at
// 1 a parent whose turn is open dispatches a child. The parent gives its
// slot back for the wait, so the child runs (it could never otherwise), the
// parent takes a slot again before its result is sent, and when its own turn
// ends the slot counters are back where they started.
// Kills: dropping yieldSlot leaves the child queued behind the parent, which
// the test reports as an assertion (the child waits while no result came);
// dropping reacquireSlot sends the result with the parent holding no slot
// (assertion on the running count at delivery).
func TestDispatchAtConcurrencyLimitOneBothComplete(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	one := int32(1)
	rig.provider = sqlc.Provider{ID: provider, Name: "p", ConcurrencyLimit: &one}
	key := slotKey(provider)
	if r, w := rig.runner.slots.counts(key); r != 0 || w != 0 {
		t.Fatalf("slot counts at the start = %d, %d, want 0, 0", r, w)
	}
	parent := rig.startProvider(t, "parent task", rig.provider)
	rig.scriptFor(parent.idStr, rig.hang())
	rig.hello(t, parent)
	ps := rig.sessionOf(t, parent)
	waitUntil(t, "the parent holds the slot", func() bool { r, w := rig.runner.slots.counts(key); return r == 1 && w == 0 })

	// At delivery the parent must hold its slot again: record the counts the
	// moment the result is sent.
	var atDelivery [2]int
	var seen sync.Once
	ps.mu.Lock()
	ps.onDispatch = func() { seen.Do(func() { atDelivery[0], atDelivery[1] = rig.runner.slots.counts(key) }) }
	ps.mu.Unlock()
	sendDispatch(ps, "d1", "work")
	waitUntil(t, "the result, or a child stuck waiting for the slot", func() bool {
		if ps.dispatchResult("d1") != nil {
			return true
		}
		_, w := rig.runner.slots.counts(key)
		return w > 0
	})
	res := ps.dispatchResult("d1")
	if res == nil {
		t.Fatal("the child is waiting for a provider slot the parent did not yield")
	}
	if res.GetText() != "child reply" || res.GetError() != "" {
		t.Fatalf("result = %+v, want the child's reply", res)
	}
	if atDelivery != [2]int{1, 0} {
		t.Errorf("slot counts when the result was sent = %v, want the parent holding its slot again: [1 0]", atDelivery)
	}
	finishedWithin(t, "the child", rig.children[0])
	// The parent's turn ends: nothing is held.
	ps.send(agentEvent("main", rig.plan.next(), &harnessv1.Message{Text: "done"}),
		agentEvent("main", rig.plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-" + ps.promptList()[0][:strings.Index(ps.promptList()[0], "|")], PromptId: ps.promptList()[0][:strings.Index(ps.promptList()[0], "|")], Success: true}))
	waitUntil(t, "the slot counters are back at 0, 0", func() bool { r, w := rig.runner.slots.counts(key); return r == 0 && w == 0 })
}

// TestDispatchRefusedFromAnUnattendedSession: a request from an
// unattended run is refused before anything is reserved, created or
// launched: no launcher call, no second harness, nothing reserved.
// Kills: dropping the unattended check lets the request launch a child
// (assertion on the launch count).
func TestDispatchRefusedFromAnUnattendedSession(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.launcher.caps = &harnessv1.Capabilities{Unattended: true}
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	p := labPlan{cfg: LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env: map[string]string{"ANTHROPIC_API_KEY": convSecret}, secret: []byte(convSecret),
		harness: LabHarness{Image: "registry.invalid/harness:1"}}
	parent, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1, Unattended: true}, p, "task", nil)
	if err != nil {
		t.Fatal(err)
	}
	rig.scriptFor(parent.idStr, rig.hang())
	rig.hello(t, parent)
	ps := rig.sessionOf(t, parent)
	sendDispatch(ps, "d1", "work")
	res := rig.refusedWithout(t, ps, "d1", 0)
	if res == nil || !strings.Contains(res.GetError(), "unattended conversation cannot start sub-agents") {
		t.Fatalf("result = %+v, want the refusal", res)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Errorf("%d harnesses launched, want only the parent's", n)
	}
	rig.runner.mu.Lock()
	defer rig.runner.mu.Unlock()
	if n := rig.runner.reserved.byProject[parent.projectID]; n != 0 {
		t.Errorf("%d places reserved after the refusal, want 0", n)
	}
}

// TestDispatchWaitEndsWhenTheParentIsSuperseded: a newer launch taking the
// session ends the dispatch wait with its own words, not by waiting for
// the child.
// Kills: removing `case <-r.supersededC` leaves the wait to the child or the
// context, whose error reads "ended before" or arrives after the child is
// stopped (assertion on the text).
func TestDispatchWaitEndsWhenTheParentIsSuperseded(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.hangChildren()
	parent, ps := rig.parentRun(t)
	sendDispatch(ps, "d1", "work")
	waitUntil(t, "a child", func() bool { rig.mu.Lock(); defer rig.mu.Unlock(); return len(rig.children) == 1 })
	parent.supersede("test")
	res := ps.waitResult(t, "d1")
	if !strings.Contains(res.GetError(), "taken over by a newer launch") {
		t.Fatalf("result = %+v, want the supersession named", res)
	}
}

// TestDispatchFailedYieldReleasesItsReservation: a request whose slot yield
// fails (the run has ended) gives its reserved place back, so the project's
// and the parent's counts return to 0.
// Kills: removing the release() after a failed yieldSlot leaves the place
// reserved for good (assertion on the counts).
func TestDispatchFailedYieldReleasesItsReservation(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	parent, _ := rig.parentRun(t)
	parent.requestStop()
	finishedWithin(t, "the parent", parent)
	// The run is over, and so is its closed-to-children mark, as a request
	// that raced the end would see it.
	rig.runner.mu.Lock()
	parent.childrenClosed = false
	rig.runner.mu.Unlock()
	no := false
	res := parent.dispatchOne(&harnessv1.DispatchRequested{RequestId: "d1", ToolCallId: "t1", Prompt: "work", Background: &no})
	if !strings.Contains(res.GetError(), "ended before the sub-agent could start") {
		t.Fatalf("result = %+v, want the yield's failure", res)
	}
	rig.runner.mu.Lock()
	defer rig.runner.mu.Unlock()
	if n, m := rig.runner.reserved.byProject[parent.projectID], rig.runner.reserved.byParent[parent.idStr]; n != 0 || m != 0 {
		t.Errorf("reserved after a failed yield: project %d, parent %d, want 0 and 0", n, m)
	}
	if n := len(rig.runner.reserved.pending[parent.idStr]); n != 0 {
		t.Errorf("%d reservations pending, want 0", n)
	}
}

// TestDispatchChildTakesItsOwnReservation: two requests of one parent are
// reserved; the child of the second (by its tool call) registers first and
// takes the second's place, not the oldest's.
// Kills: taking the oldest regardless of the tool call releases "a" (assertion).
func TestDispatchChildTakesItsOwnReservation(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	parent, _ := rig.parentRun(t)
	if _, err := rig.runner.reserveChild(parent, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.runner.reserveChild(parent, "b"); err != nil {
		t.Fatal(err)
	}
	rig.runner.mu.Lock()
	defer rig.runner.mu.Unlock()
	rig.runner.takeReservationLocked(parent.idStr, "b")
	q := rig.runner.reserved.pending[parent.idStr]
	if len(q) != 1 || q[0].toolCall != "a" {
		t.Fatalf("pending after b registered = %+v, want only a", q)
	}
	if n := rig.runner.reserved.byParent[parent.idStr]; n != 1 {
		t.Errorf("reserved = %d, want 1", n)
	}
}

// TestDispatchTitleIsClean: control characters in the agent type or the
// first line of the prompt never reach a title, and a title that cannot be
// made valid is the generic one.
func TestDispatchTitleIsClean(t *testing.T) {
	t.Parallel()
	cases := []struct{ agent, prompt, want string }{
		{"re\x00vie\twer\r\n", "x", "re vie wer: x"},
		{"coder", "IMM-3097 parent tools\nmore detail", "coder: IMM-3097 parent tools"},
		{"coder", "  \n", "coder"},
		{"coder", strings.Repeat("b", 300), "coder: " + strings.Repeat("b", 70) + "..."},
		{"", "do\x1b[31m this\nsecond", "do [31m this"},
		{"\x00\x01", "\x02", "Sub-agent"},
		{strings.Repeat("a", 300), "", strings.Repeat("a", 77) + "..."},
	}
	for _, c := range cases {
		if got := dispatchTitle(&harnessv1.DispatchRequested{AgentType: c.agent, Prompt: c.prompt}); got != c.want {
			t.Errorf("title(%q, %q) = %q, want %q", c.agent, c.prompt, got, c.want)
		}
	}
}

// worktreeReply is a child behaviour that answers text and then, as the
// harness does when it ends, reports the git worktree it kept (IMM-2656).
func (rig *dispatchRig) worktreeReply(text string, w *harnessv1.WorktreeReport) func(*fakeLabSession, string) {
	return func(s *fakeLabSession, promptID string) {
		turn := "turn-" + promptID
		s.send(agentEvent("main", rig.plan.next(), &harnessv1.TurnStarted{TurnId: turn, PromptId: promptID}),
			agentEvent("main", rig.plan.next(), &harnessv1.Message{Text: text}),
			agentEvent("main", rig.plan.next(), &harnessv1.TurnCompleted{TurnId: turn, PromptId: promptID, Success: true}),
			&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_WorktreeReport{WorktreeReport: w}})
	}
}

func (rig *dispatchRig) noticeCodes(t *testing.T) []string {
	t.Helper()
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	var out []string
	for _, e := range rig.store.events {
		if e.Kind == noticeEventKind {
			var body map[string]SessionNotice
			if err := json.Unmarshal(e.Event, &body); err == nil {
				out = append(out, body["notice"].Code)
			}
		}
	}
	return out
}

// TestDispatchResultNamesAKeptWorktree: a child that ends with a kept git
// worktree gets it into the result, so the parent and the user can find the
// work: its path and branch in the text, and branch and head on the result
// when the branch holds commits. A worktree with only uncommitted changes
// names the path but sets no branch/head (the harness words those as
// commits). The worktree report is not stored as an event, and a notice
// records it on the child. A reply with no report (removed or shared) is
// returned as it was.
// Kills: dropping worktreeOutcome gives the bare reply (assertion); setting
// Branch/Head unconditionally fails the uncommitted case (assertion);
// dropping the `continue` after recordWorktree stores an "unknown" event
// (assertion).
func TestDispatchResultNamesAKeptWorktree(t *testing.T) {
	t.Parallel()
	t.Run("commits", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		_, ps := rig.parentRun(t)
		rig.setBehavior(rig.worktreeReply("fixed it", &harnessv1.WorktreeReport{
			Path: "/workspace/.huddle/worktrees/c1", Branch: "huddle/c1", Head: "abc123", HasCommits: true}))
		sendDispatch(ps, "d1", "work")
		res := ps.waitResult(t, "d1")
		if res.GetError() != "" || res.GetBranch() != "huddle/c1" || res.GetHead() != "abc123" {
			t.Fatalf("result = %+v, want the branch and head and no error", res)
		}
		for _, want := range []string{"fixed it", "/workspace/.huddle/worktrees/c1", "huddle/c1", "commits the main branch lacks"} {
			if !strings.Contains(res.GetText(), want) {
				t.Errorf("result text %q is missing %q", res.GetText(), want)
			}
		}
		waitUntil(t, "the worktree notice", func() bool { return len(rig.noticeCodes(t)) > 0 })
		if got := rig.noticeCodes(t); len(got) != 1 || got[0] != NoticeWorktreeKept {
			t.Errorf("notices = %v, want one %s", got, NoticeWorktreeKept)
		}
		rig.store.mu.Lock()
		defer rig.store.mu.Unlock()
		for _, e := range rig.store.events {
			if e.Kind == "unknown" {
				t.Errorf("an event of kind unknown was stored: %s", e.Event)
			}
		}
	})
	t.Run("uncommitted only", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		_, ps := rig.parentRun(t)
		rig.setBehavior(rig.worktreeReply("half done", &harnessv1.WorktreeReport{
			Path: "/workspace/.huddle/worktrees/c2", Branch: "huddle/c2", Head: "base", Dirty: true}))
		sendDispatch(ps, "d1", "work")
		res := ps.waitResult(t, "d1")
		if res.GetBranch() != "" || res.GetHead() != "" {
			t.Errorf("result branch %q head %q, want none: nothing was committed", res.GetBranch(), res.GetHead())
		}
		if !strings.Contains(res.GetText(), "uncommitted or untracked changes") || !strings.Contains(res.GetText(), "/workspace/.huddle/worktrees/c2") {
			t.Errorf("result text %q does not say where the uncommitted work is", res.GetText())
		}
	})
	t.Run("failed child keeps the note on the error", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		_, ps := rig.parentRun(t)
		rig.setBehavior(func(s *fakeLabSession, promptID string) {
			turn := "turn-" + promptID
			s.send(agentEvent("main", rig.plan.next(), &harnessv1.TurnStarted{TurnId: turn, PromptId: promptID}),
				agentEvent("main", rig.plan.next(), &harnessv1.TurnCompleted{TurnId: turn, PromptId: promptID, Error: "boom"}),
				&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_WorktreeReport{WorktreeReport: &harnessv1.WorktreeReport{
					Path: "/workspace/.huddle/worktrees/c3", Branch: "huddle/c3", Dirty: true}}})
		})
		sendDispatch(ps, "d1", "work")
		res := ps.waitResult(t, "d1")
		if res.GetText() != "" || !strings.Contains(res.GetError(), "turn failed: boom") || !strings.Contains(res.GetError(), "/workspace/.huddle/worktrees/c3") {
			t.Fatalf("result = %+v, want the failure and the kept worktree's path in the error", res)
		}
	})
	t.Run("removed", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		_, ps := rig.parentRun(t)
		rig.setBehavior(rig.reply("plain"))
		sendDispatch(ps, "d1", "work")
		res := ps.waitResult(t, "d1")
		if res.GetText() != "plain" || res.GetBranch() != "" || res.GetHead() != "" {
			t.Errorf("result = %+v, want the bare reply", res)
		}
		if got := rig.noticeCodes(t); len(got) != 0 {
			t.Errorf("notices = %v, want none", got)
		}
	})
	t.Run("shared with a reason raises a notice (IMM-2935)", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		_, ps := rig.parentRun(t)
		rig.setBehavior(rig.worktreeReply("plain", &harnessv1.WorktreeReport{State: "shared", Error: "the repository has no commits"}))
		sendDispatch(ps, "d1", "work")
		res := ps.waitResult(t, "d1")
		if res.GetText() != "plain" || res.GetBranch() != "" {
			t.Errorf("result = %+v, want the bare reply", res)
		}
		// A short bounded wait: the notice is raised before the dispatch result.
		for end := time.Now().Add(3 * time.Second); len(rig.noticeCodes(t)) == 0 && time.Now().Before(end); {
			time.Sleep(5 * time.Millisecond)
		}
		if got := rig.noticeCodes(t); len(got) != 1 || got[0] != NoticeWorktreeShared {
			t.Errorf("notices = %v, want one %s", got, NoticeWorktreeShared)
		}
	})
	t.Run("killed child: no report at all", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		rig.noReport = true
		_, ps := rig.parentRun(t)
		rig.setBehavior(rig.reply("partial"))
		sendDispatch(ps, "d1", "work")
		res := ps.waitResult(t, "d1")
		id := rig.children[0].spec.Env[WorktreeIDEnv]
		want := "the sub-agent ended without cleanup; its worktree may remain at /workspace/.huddle/worktrees/" + id + " on branch huddle/" + id
		if id == "" || !strings.Contains(res.GetText(), "partial") || !strings.Contains(res.GetText(), want) {
			t.Errorf("result text %q, want the reply and %q", res.GetText(), want)
		}
		waitUntil(t, "the orphan notice", func() bool { return len(rig.noticeCodes(t)) > 0 })
		if got := rig.noticeCodes(t); len(got) != 1 || got[0] != NoticeWorktreeKept {
			t.Errorf("notices = %v, want one %s", got, NoticeWorktreeKept)
		}
	})
	t.Run("a root's report is ignored", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		parent, ps := rig.parentRun(t)
		ps.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_WorktreeReport{WorktreeReport: &harnessv1.WorktreeReport{Path: "/x", Branch: "huddle/x", State: "kept", Dirty: true}}})
		time.Sleep(100 * time.Millisecond)
		parent.mu.Lock()
		got, reported := parent.worktree, parent.worktreeReported
		parent.mu.Unlock()
		if got != nil || reported || len(rig.noticeCodes(t)) != 0 {
			t.Errorf("a root kept %v (reported %v), notices %v; want it ignored", got, reported, rig.noticeCodes(t))
		}
	})
}
