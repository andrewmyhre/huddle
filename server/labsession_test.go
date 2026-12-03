package server

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests cover the interactive session (IMM-2100): a run that stays
// open across prompts, its caps and its stop. They use the
// fakes of harnessfakes_test.go. None waits on a wall-clock timer: the idle timer is a
// fakeIdle the test fires.

// sessionPlan scripts a harness answering lab prompts. For prompt n it
// starts tools[n] distinct tool calls, then completes the turn (turn id
// turn-<n>) unless hang[n], and never reuses an agent seq, so the counter's
// de-duplication sees every event as new.
type sessionPlan struct {
	mu    sync.Mutex
	seq   uint64
	tools map[int]int
	hang  map[int]bool
	// steps[n] is sent after prompt n's tools, one event per character: e a
	// ProviderError the SDK retries, E one it gave up with, m a Message, t a
	// ToolStarted (IMM-2103).
	steps map[int]string
	// bare[n] completes prompt n's turn with no answer Message.
	bare map[int]bool
	// late[n] sends prompt n's TurnStarted after its steps, not first, as
	// the Claude harness does since IMM-2196 when the model calls fail and
	// retry before the CLI's first frame stamped with the prompt's uuid
	// (IMM-2203).
	late map[int]bool
	// fail[n] completes prompt n's turn failed with no answer Message and,
	// with late[n], with no TurnStarted at all: the SDK gave up before the
	// model said anything.
	fail map[int]bool
	// clock, when set, moves on by took[n] before prompt n's turn completes.
	clock *labClock
	took  map[int]time.Duration
}

func (p *sessionPlan) next() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seq++
	return p.seq
}

func (p *sessionPlan) answer(s *fakeLabSession, promptID string) {
	n, err := strconv.Atoi(promptID[strings.LastIndex(promptID, "-")+1:])
	if err != nil {
		panic("prompt id without a number: " + promptID)
	}
	turn := fmt.Sprintf("turn-%d", n)
	if !p.late[n] {
		s.send(agentEvent("main", p.next(), &harnessv1.TurnStarted{TurnId: turn, PromptId: promptID}))
	}
	for i := 0; i < p.tools[n]; i++ {
		s.send(agentEvent("main", p.next(), &harnessv1.ToolStarted{ToolCallId: fmt.Sprintf("p%d-t%d", n, i), Name: "WebSearch"}))
	}
	for i, c := range p.steps[n] {
		switch c {
		case 'e':
			s.send(agentEvent("main", p.next(), &harnessv1.ProviderError{StatusCode: 500, Kind: "server_error",
				Message: fmt.Sprintf("retry %d of prompt %d", i+1, n), Retrying: true, Attempt: uint32(i + 1), MaxRetries: 10}))
		case 'E':
			s.send(agentEvent("main", p.next(), &harnessv1.ProviderError{StatusCode: 500, Kind: "server_error",
				Message: fmt.Sprintf("gave up in prompt %d", n)}))
		case 'm':
			s.send(agentEvent("main", p.next(), &harnessv1.Message{Text: "partial"}))
		case 't':
			s.send(agentEvent("main", p.next(), &harnessv1.ToolStarted{ToolCallId: fmt.Sprintf("p%d-s%d", n, i), Name: "WebSearch"}))
		default:
			panic("sessionPlan: unknown step " + string(c))
		}
	}
	if p.hang[n] {
		return
	}
	if p.clock != nil {
		p.clock.advance(p.took[n])
	}
	if p.fail[n] {
		s.send(agentEvent("main", p.next(), &harnessv1.TurnCompleted{TurnId: turn, PromptId: promptID, Error: "the provider kept failing"}))
		return
	}
	if p.late[n] {
		s.send(agentEvent("main", p.next(), &harnessv1.TurnStarted{TurnId: turn, PromptId: promptID}))
	}
	if p.bare[n] {
		s.send(agentEvent("main", p.next(), &harnessv1.TurnCompleted{TurnId: turn, PromptId: promptID, Success: true}))
		return
	}
	s.send(
		agentEvent("main", p.next(), &harnessv1.Message{Text: "answer " + strconv.Itoa(n)}),
		agentEvent("main", p.next(), &harnessv1.TurnCompleted{TurnId: turn, PromptId: promptID, Success: true}),
	)
}

// endBetweenTurns ends r between turns, the way a redirect does and the way
// the retired idle timeout did (IMM-2638): its harness is stopped and the
// session ends idle, resumable.
func endBetweenTurns(t *testing.T, r *sessionRun) {
	t.Helper()
	waitUntil(t, "the run between turns", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.helloed && !r.turnOpenLocked()
	})
	r.endForRedirect()
}

// fakeIdle hands a run timer the test fires by hand (the compaction
// deadline since IMM-2638 retired the idle timer).
type fakeIdle struct {
	mu     sync.Mutex
	timers []*fakeTimer
}

type fakeTimer struct {
	c       chan time.Time
	stopped bool
}

func (f *fakeIdle) start(time.Duration) (<-chan time.Time, func() bool) {
	t := &fakeTimer{c: make(chan time.Time, 1)}
	f.mu.Lock()
	f.timers = append(f.timers, t)
	f.mu.Unlock()
	return t.c, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		t.stopped = true
		return true
	}
}

// timer is the i-th timer started, or nil.
func (f *fakeIdle) timer(i int) *fakeTimer {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.timers) {
		return nil
	}
	return f.timers[i]
}

func (f *fakeIdle) isStopped(i int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.timers[i].stopped
}
