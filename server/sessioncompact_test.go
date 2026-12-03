package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests cover the context fill and compaction on request (IMM-2455):
// the session read's context, POST .../compact with its refusals, and
// the hold on the queue while a compaction runs.

// CompactContext (IMM-2455) reaches the fake harness's model of it.
func (s *fakeLabSession) CompactContext(_ context.Context, requestID string) error {
	compactCalls.Store(s, append(compactList(s), requestID))
	if f, ok := compactHooks.Load(s); ok {
		f.(func(string))(requestID)
	}
	if e, ok := compactErrors.Load(s); ok {
		return e.(error)
	}
	return nil
}

var (
	// compactHooks answer a session's CompactContext, compactErrors are the
	// errors it returns, and compactCalls the request ids it was sent.
	compactHooks  sync.Map // *fakeLabSession -> func(string)
	compactErrors sync.Map // *fakeLabSession -> error
	compactCalls  sync.Map // *fakeLabSession -> []string
)

func compactList(s *fakeLabSession) []string {
	v, _ := compactCalls.Load(s)
	l, _ := v.([]string)
	return append([]string(nil), l...)
}

// emit sends the main agent's events in the harness's own seq order.
func (h *serialHarness) emit(s *fakeLabSession, kinds ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, k := range kinds {
		s.send(agentEvent("main", h.next(), k))
	}
}

func fill(used, window int64) *harnessv1.ContextUsage {
	return &harnessv1.ContextUsage{UsedTokens: used, WindowTokens: window, Estimated: true, Model: "claude-test"}
}

func compaction(phase harnessv1.CompactionPhase, id, errText string) *harnessv1.Compaction {
	return &harnessv1.Compaction{Phase: phase, Trigger: harnessv1.CompactionTrigger_COMPACTION_TRIGGER_MANUAL, RequestId: id, Error: errText}
}

const (
	phaseStarted  = harnessv1.CompactionPhase_COMPACTION_PHASE_STARTED
	phaseFinished = harnessv1.CompactionPhase_COMPACTION_PHASE_FINISHED
)

// compactRig is a session on the serial harness whose Hello says
// compact_context, with its first turn done and a first fill reported.
type compactRig struct {
	*convAPIRig
	h    *serialHarness
	c    Conversation
	sess *fakeLabSession
	run  *sessionRun
}

func newCompactRig(t *testing.T, caps *harnessv1.Capabilities) *compactRig {
	t.Helper()
	rig := newConvAPIRig(t, nil)
	h := newSerialHarness(func(string) bool { return false })
	h.install(rig.launcher)
	rig.launcher.mu.Lock()
	rig.launcher.caps = caps
	rig.launcher.mu.Unlock()
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	s := &compactRig{convAPIRig: rig, h: h, c: c, sess: rig.launcher.all()[0], run: rig.api.runner.activeSession(c.ID)}
	waitUntil(t, "the run goes idle", func() bool { return s.get(t, c.ID).Body.Conversation.Status == SessionIdle })
	return s
}

var compactCaps = &harnessv1.Capabilities{PromptConsumed: true, CompactContext: true, ContextUsageEvents: true}

func (s *compactRig) compact(t *testing.T) (*httpRecorderBody, int) {
	t.Helper()
	rec := s.do(t, http.MethodPost, convPath(ConversationCompactPath, s.project, s.c.ID), "")
	var body httpRecorderBody
	if rec.Code == http.StatusAccepted {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
	}
	return &body, rec.Code
}

type httpRecorderBody struct {
	RequestID   string    `json:"request_id"`
	RequestedBy string    `json:"requested_by"`
	RequestedAt time.Time `json:"requested_at"`
}

func (s *compactRig) context(t *testing.T) *ConversationContext {
	t.Helper()
	return s.get(t, s.c.ID).Body.Conversation.Context
}

// The Done-when of IMM-2455: a client reads the fill, compacts, sees
// STARTED and FINISHED with trigger MANUAL carrying its request id, and the
// fill drops.
func TestCompactEndToEnd(t *testing.T) {
	t.Parallel()
	s := newCompactRig(t, compactCaps)
	if got := s.context(t); got != nil {
		t.Fatalf("context before any reading = %+v, want absent", got)
	}
	s.h.emit(s.sess, fill(150000, 200000))
	waitUntil(t, "the fill is read", func() bool { return s.context(t) != nil })
	if got := s.context(t); got.UsedTokens != 150000 || got.WindowTokens != 200000 || got.Fraction != 0.75 || !got.Estimated || got.Model != "claude-test" || got.MeasuredAt.IsZero() {
		t.Fatalf("context = %+v, want 150000 of 200000, 0.75, estimated", got)
	}
	compactHooks.Store(s.sess, func(id string) {
		go s.h.emit(s.sess, compaction(phaseStarted, id, ""), compaction(phaseFinished, id, ""), fill(30000, 200000))
	})
	body, code := s.compact(t)
	if code != http.StatusAccepted || body.RequestID == "" || body.RequestedBy != testSub || body.RequestedAt.IsZero() {
		t.Fatalf("compact = %d %+v, want 202 with the request, by %s", code, body, testSub)
	}
	if got := compactList(s.sess); len(got) != 1 || got[0] != body.RequestID {
		t.Fatalf("CompactContext calls = %v, want [%s]", got, body.RequestID)
	}
	waitUntil(t, "the fill drops", func() bool { c := s.context(t); return c != nil && c.UsedTokens == 30000 })
	if out := s.get(t, s.c.ID).Body.Conversation; out.Compacting || out.Context.Fraction != 0.15 {
		t.Errorf("after the compaction: compacting %v, context %+v", out.Compacting, out.Context)
	}
	var phases []string
	waitUntil(t, "the compaction events are stored", func() bool {
		phases = nil
		for _, e := range s.db.storedEvents(s.c.ID) {
			if e.Kind != "compaction" {
				continue
			}
			var m struct {
				AgentEvent struct {
					Compaction struct {
						Phase, Trigger string
						RequestID      string `json:"request_id"`
					} `json:"compaction"`
				} `json:"agent_event"`
			}
			if err := json.Unmarshal(e.Event, &m); err != nil {
				t.Fatal(err)
			}
			c := m.AgentEvent.Compaction
			phases = append(phases, c.Phase+"/"+c.Trigger+"/"+c.RequestID)
		}
		return len(phases) == 2
	})
	want := "COMPACTION_PHASE_STARTED/COMPACTION_TRIGGER_MANUAL/" + body.RequestID + ",COMPACTION_PHASE_FINISHED/COMPACTION_TRIGGER_MANUAL/" + body.RequestID
	if strings.Join(phases, ",") != want {
		t.Errorf("stored compactions = %v, want %s", phases, want)
	}
	if k := s.storedKinds(s.c.ID); k[contextUsageKind] != 2 {
		t.Errorf("stored context_usage events = %d, want 2", k[contextUsageKind])
	}
	// The same harness takes the next message.
	if rec := s.send(t, s.c.ID, "next"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	s.waitTurns(t, s.c.ID, 2)
}

// While a compaction runs a message is accepted and waits: the harness is
// sent nothing until the compaction's own FINISHED arrives. Another
// request's FINISHED, or a STARTED, does not lift the hold; a repeat answers
// the first request and sends nothing more.
func TestCompactHoldsTheQueue(t *testing.T) {
	t.Parallel()
	s := newCompactRig(t, compactCaps)
	first, code := s.compact(t)
	if code != http.StatusAccepted {
		t.Fatalf("compact = %d", code)
	}
	again, code := s.compact(t)
	if code != http.StatusAccepted || again.RequestID != first.RequestID || !again.RequestedAt.Equal(first.RequestedAt) {
		t.Fatalf("repeat = %d %+v, want 202 with the first request %+v", code, again, first)
	}
	if got := compactList(s.sess); len(got) != 1 {
		t.Fatalf("CompactContext calls = %v, want one", got)
	}
	if !s.get(t, s.c.ID).Body.Conversation.Compacting {
		t.Error("compacting = false while a compaction runs")
	}
	if rec := s.send(t, s.c.ID, "while compacting"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	held := func() {
		t.Helper()
		time.Sleep(50 * time.Millisecond)
		if got := sentIDs(s.sess); len(got) != 1 {
			t.Fatalf("the harness was sent %v during the compaction, want only the first message", got)
		}
	}
	held()
	s.h.emit(s.sess, compaction(phaseStarted, first.RequestID, ""))
	held()
	s.h.emit(s.sess, compaction(phaseFinished, "someone-else", ""))
	held()
	s.h.emit(s.sess, compaction(phaseFinished, first.RequestID, ""))
	waitUntil(t, "the message goes once the compaction is over", func() bool { return len(sentIDs(s.sess)) == 2 })
	s.waitTurns(t, s.c.ID, 2)
	if s.get(t, s.c.ID).Body.Conversation.Compacting {
		t.Error("compacting = true after FINISHED")
	}
}

// A compaction the harness refused or that failed is a FINISHED with an
// error: it lifts the hold all the same, and the next request is a new one.
func TestCompactFailedLiftsTheHold(t *testing.T) {
	t.Parallel()
	s := newCompactRig(t, compactCaps)
	compactHooks.Store(s.sess, func(id string) {
		go s.h.emit(s.sess, compaction(phaseFinished, id, "Not enough messages to compact."))
	})
	first, code := s.compact(t)
	if code != http.StatusAccepted {
		t.Fatalf("compact = %d", code)
	}
	waitUntil(t, "the hold lifts", func() bool { return !s.get(t, s.c.ID).Body.Conversation.Compacting })
	second, code := s.compact(t)
	if code != http.StatusAccepted || second.RequestID == first.RequestID {
		t.Fatalf("second compact = %d %+v, want a new request", code, second)
	}
}

// Refusals send nothing and hold nothing.
func TestCompactRefusals(t *testing.T) {
	t.Parallel()
	t.Run("a turn is running", func(t *testing.T) {
		rig := newConvAPIRig(t, nil)
		h := newSerialHarness(func(string) bool { return true })
		h.install(rig.launcher)
		rig.launcher.mu.Lock()
		rig.launcher.caps = compactCaps
		rig.launcher.mu.Unlock()
		c := rig.create(t, "a long task")
		waitUntil(t, "the turn runs", func() bool {
			out := rig.get(t, c.ID)
			return len(out.Body.Messages) == 1 && out.Body.Messages[0].TurnID != ""
		})
		rec := rig.do(t, http.MethodPost, convPath(ConversationCompactPath, rig.project, c.ID), "")
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not idle") {
			t.Fatalf("compact mid-turn = %d %s, want 409 not idle", rec.Code, rec.Body)
		}
		sess := rig.launcher.all()[0]
		if got := compactList(sess); len(got) != 0 {
			t.Errorf("a refused compact reached the harness: %v", got)
		}
		h.complete(sess)
		rig.waitTurns(t, c.ID, 1)
	})
	t.Run("a message is queued", func(t *testing.T) {
		s := newCompactRig(t, compactCaps)
		s.run.mu.Lock()
		s.run.prompts = append(s.run.prompts, labPrompt{n: 99, id: "queued"})
		s.run.mu.Unlock()
		if _, err := s.run.compact(context.Background(), "u1"); !errors.Is(err, errCompactBusy) {
			t.Errorf("compact with an unsent message = %v, want errCompactBusy", err)
		}
		s.run.mu.Lock()
		s.run.prompts = s.run.prompts[:len(s.run.prompts)-1]
		s.run.interrupting = "turn-x"
		s.run.mu.Unlock()
		if _, err := s.run.compact(context.Background(), "u1"); !errors.Is(err, errCompactBusy) {
			t.Errorf("compact while a turn is being cut = %v, want errCompactBusy", err)
		}
		// A turn the agent runs with nothing the run counts in flight (an
		// unprompted turn): its message sent and not done.
		s.run.mu.Lock()
		s.run.interrupting = ""
		s.run.prompts = append(s.run.prompts, labPrompt{n: 98, id: "open", sent: true})
		s.run.mu.Unlock()
		if _, err := s.run.compact(context.Background(), "u1"); !errors.Is(err, errCompactBusy) {
			t.Errorf("compact with a turn open = %v, want errCompactBusy", err)
		}
		s.run.mu.Lock()
		s.run.prompts = s.run.prompts[:len(s.run.prompts)-1]
		s.run.inFlight = true
		s.run.mu.Unlock()
		if _, err := s.run.compact(context.Background(), "u1"); !errors.Is(err, errCompactBusy) {
			t.Errorf("compact in flight = %v, want errCompactBusy", err)
		}
		s.run.mu.Lock()
		s.run.inFlight = false
		s.run.helloed = false
		s.run.mu.Unlock()
		if _, err := s.run.compact(context.Background(), "u1"); !errors.Is(err, errCompactNotReady) {
			t.Errorf("compact before Hello = %v, want errCompactNotReady", err)
		}
		s.run.mu.Lock()
		s.run.helloed = true
		s.run.closing = true
		s.run.mu.Unlock()
		if _, err := s.run.compact(context.Background(), "u1"); !errors.Is(err, errSessionEnded) {
			t.Errorf("compact while ending = %v, want errSessionEnded", err)
		}
		s.run.mu.Lock()
		s.run.closing = false
		s.run.mu.Unlock()
		if got := compactList(s.sess); len(got) != 0 {
			t.Errorf("a refused compact reached the harness: %v", got)
		}
	})
	t.Run("the harness cannot compact", func(t *testing.T) {
		s := newCompactRig(t, &harnessv1.Capabilities{PromptConsumed: true, ContextUsageEvents: true})
		if _, code := s.compact(t); code != http.StatusNotImplemented {
			t.Fatalf("compact without the capability = %d, want 501", code)
		}
		if got := compactList(s.sess); len(got) != 0 {
			t.Errorf("the harness was sent %v", got)
		}
	})
	t.Run("the send fails", func(t *testing.T) {
		s := newCompactRig(t, compactCaps)
		compactErrors.Store(s.sess, errors.New("stream gone"))
		if _, code := s.compact(t); code != http.StatusInternalServerError {
			t.Fatalf("compact on a failed send = %d, want 500", code)
		}
		if s.get(t, s.c.ID).Body.Conversation.Compacting {
			t.Error("a failed send left the hold armed")
		}
		compactErrors.Delete(s.sess)
	})
	t.Run("no harness runs it here", func(t *testing.T) {
		s := newCompactRig(t, compactCaps)
		s.h.emit(s.sess, fill(5000, 100000))
		waitUntil(t, "the fill is read", func() bool { return s.context(t) != nil })
		if rec := s.do(t, http.MethodPost, convPath(ConversationStopPath, s.project, s.c.ID), ""); rec.Code != http.StatusOK {
			t.Fatalf("stop = %d: %s", rec.Code, rec.Body)
		}
		waitUntil(t, "the run is gone", func() bool { return s.api.runner.activeSession(s.c.ID) == nil })
		rec := s.do(t, http.MethodPost, convPath(ConversationCompactPath, s.project, s.c.ID), "")
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not running") {
			t.Fatalf("compact of a stopped session = %d %s, want 409 not running", rec.Code, rec.Body)
		}
		// Its last reading is still read back, from the stored events.
		if got := s.context(t); got == nil || got.UsedTokens != 5000 || got.Fraction != 0.05 {
			t.Errorf("stored context = %+v, want 5000 of 100000", got)
		}
	})
}

// A compaction whose FINISHED never comes (its CompactContext frame lost,
// a harness that breaks the contract) is ended by the run past its
// deadline: a FINISHED with an error is stored for it, the hold lifts, and
// the message that waited goes on the slot it held. A FINISHED of the
// harness after that changes nothing.
func TestCompactDeadline(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	h := newSerialHarness(func(string) bool { return false })
	h.install(rig.launcher)
	rig.launcher.mu.Lock()
	rig.launcher.caps = compactCaps
	rig.launcher.mu.Unlock()
	deadline := &fakeIdle{}
	var asked time.Duration
	rig.api.runner.compactTimer = func(d time.Duration) (<-chan time.Time, func() bool) {
		asked = d
		return deadline.start(d)
	}
	handled := make(chan struct{}, 4)
	rig.api.runner.compactExpiryHook = func() { handled <- struct{}{} }
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	waitUntil(t, "the run goes idle", func() bool { return rig.get(t, c.ID).Body.Conversation.Status == SessionIdle })
	run := rig.api.runner.activeSession(c.ID)
	sess := rig.launcher.all()[0]
	req, err := run.compact(context.Background(), "u1")
	if err != nil {
		t.Fatal(err)
	}
	if deadline.timer(0) == nil || asked != defaultCompactDeadline {
		t.Fatalf("deadline timer = %v for %v, want one for %v", deadline.timer(0), asked, defaultCompactDeadline)
	}
	if rec := rig.send(t, c.ID, "waits"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	if got := sentIDs(sess); len(got) != 1 {
		t.Fatalf("sent %v during the compaction", got)
	}
	deadline.timer(0).c <- time.Now()
	select {
	case <-handled:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the expiry never reached the drive loop")
	}
	run.mu.Lock()
	pending := run.compacting.id
	run.mu.Unlock()
	if pending != "" {
		t.Fatalf("compacting = %q after the deadline, want the hold lifted", pending)
	}
	if got := sentIDs(sess); len(got) != 2 {
		t.Errorf("sent %v after the deadline, want the waiting message", got)
	}
	run.flush()
	var finished []string
	for _, e := range rig.db.storedEvents(c.ID) {
		if e.Kind != "compaction" {
			continue
		}
		var m struct {
			AgentEvent struct {
				Compaction struct {
					Phase, Error string
					RequestID    string `json:"request_id"`
				} `json:"compaction"`
			} `json:"agent_event"`
		}
		if err := json.Unmarshal(e.Event, &m); err != nil {
			t.Fatal(err)
		}
		finished = append(finished, m.AgentEvent.Compaction.Phase+"/"+m.AgentEvent.Compaction.RequestID+"/"+m.AgentEvent.Compaction.Error)
	}
	want := "COMPACTION_PHASE_FINISHED/" + req.id + "/" + compactExpiredReason(defaultCompactDeadline)
	if len(finished) != 1 || finished[0] != want {
		t.Errorf("stored compactions = %v, want [%s]", finished, want)
	}
	if !strings.HasPrefix(compactExpiredReason(time.Minute), "no answer from the harness") {
		t.Errorf("reason = %q", compactExpiredReason(time.Minute))
	}
	// The harness's own FINISHED, late, is stored and holds nothing.
	h.emit(sess, compaction(phaseFinished, req.id, ""))
	waitUntil(t, "the waiting message's turn completes", func() bool {
		ms := rig.get(t, c.ID).Body.Messages
		return len(ms) == 2 && ms[1].CompletedAt != nil
	})
	// An expiry of a request that is over (the timer firing as its
	// FINISHED lands) records nothing.
	run.compactExpired <- req.id
	<-handled
	run.flush()
	if k := rig.storedKinds(c.ID)["compaction"]; k != 2 {
		t.Errorf("stored compactions = %d, want 2 (the expiry's and the harness's late one)", k)
	}
}

// A compaction that finishes ends its deadline's wait.
func TestCompactDeadlineEndsWithTheCompaction(t *testing.T) {
	t.Parallel()
	s := newCompactRig(t, compactCaps)
	stopped := make(chan struct{})
	s.api.runner.compactTimer = func(time.Duration) (<-chan time.Time, func() bool) {
		return make(chan time.Time), func() bool { close(stopped); return true }
	}
	compactHooks.Store(s.sess, func(id string) { go s.h.emit(s.sess, compaction(phaseFinished, id, "")) })
	if _, code := s.compact(t); code != http.StatusAccepted {
		t.Fatalf("compact = %d", code)
	}
	select {
	case <-stopped:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the deadline's timer was never stopped")
	}
}

// contextFrom: the fraction, and a window of 0.
func TestContextFrom(t *testing.T) {
	t.Parallel()
	at := time.Unix(1700000000, 0)
	if got := contextFrom(fill(250, 200), at); got.Fraction != 1.25 || !got.MeasuredAt.Equal(at) {
		t.Errorf("over the window = %+v, want fraction 1.25", got)
	}
	if got := contextFrom(&harnessv1.ContextUsage{UsedTokens: 10}, at); got.Fraction != 0 || got.WindowTokens != 0 || got.Estimated {
		t.Errorf("no window = %+v, want fraction 0", got)
	}
}

// While the run is in flight here the read's context is the run's own,
// with nothing stored: the stored reading is only the fallback.
func TestCompactContextLiveBeforeItIsStored(t *testing.T) {
	t.Parallel()
	s := newCompactRig(t, compactCaps)
	s.h.emit(s.sess, fill(7000, 70000))
	waitUntil(t, "the reading is stored", func() bool { return s.storedKinds(s.c.ID)[contextUsageKind] == 1 })
	s.db.mu.Lock()
	for id := range s.db.events {
		delete(s.db.events, id)
	}
	s.db.mu.Unlock()
	if got := s.context(t); got == nil || got.UsedTokens != 7000 || got.Fraction != 0.1 {
		t.Errorf("live context = %+v, want the run's 7000 of 70000", got)
	}
}

// The provider slot a message waiting behind a compaction took stays with
// the session when the compaction ends: of two on a provider with one
// slot, the compacted one sends its message while the other still waits.
func TestCompactKeepsTheProvidersSlot(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(id string) bool { return !strings.HasSuffix(id, "-1") })
	h.install(rig.launcher)
	rig.launcher.mu.Lock()
	rig.launcher.caps = compactCaps
	rig.launcher.mu.Unlock()
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	a := rig.startOn(t, "a", provider, &one)
	waitUntil(t, "a is idle", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return !a.inFlight && len(a.prompts) == 1 && a.prompts[0].done
	})
	c, err := a.compact(context.Background(), "u1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.sendMessage(context.Background(), "held", "u1", nil, nil, false); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "a holds the slot for it", func() bool {
		held, _ := rig.runner.slots.counts(uuidString(provider))
		return held == 1
	})
	waitingOn(t, rig, "b", provider, &one, 1)
	sa := rig.launcher.all()[0]
	if got := sentIDs(sa); len(got) != 1 {
		t.Fatalf("a sent %v during the compaction", got)
	}
	h.emit(sa, compaction(phaseFinished, c.id, ""))
	waitUntil(t, "a or b moves", func() bool { return len(sentIDs(sa)) == 2 || len(rig.launcher.all()) > 1 })
	// b has no pod while it waits (IMM-2438): had the slot gone back to the
	// line, b would have launched.
	if n := len(rig.launcher.all()); n != 1 {
		t.Fatalf("%d harnesses launched: the slot went back to the line instead of staying with a", n)
	}
}
