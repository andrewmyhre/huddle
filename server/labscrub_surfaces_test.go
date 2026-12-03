package server

import (
	"strings"
	"testing"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// nulSplit is s with a NUL after its sixth character: the credential as
// agent output can split it (IMM-2216).
func nulSplit(s string) string { return s[:6] + "\x00" + s[6:] }

// TestLabCounterScrubsSplitCredential: the summary's final_answer and every
// error the counter records (tool, turn, agent, hook, provider) lose a
// NUL-split credential, and hold no NUL.
func TestLabCounterScrubsSplitCredential(t *testing.T) {
	t.Parallel()
	c := newLabCounter()
	leak := "leak " + nulSplit(splitSecret)
	for _, m := range []*harnessv1.FromHarness{
		agentEvent("sub", 1, &harnessv1.AgentStarted{ParentAgentId: "main"}),
		agentEvent("main", 1, &harnessv1.ToolFinished{ToolCallId: "t1", Status: harnessv1.ToolStatus_ERRORED, Error: leak}),
		agentEvent("main", 2, &harnessv1.TurnCompleted{TurnId: "turn-1", Error: leak}),
		agentEvent("sub", 2, &harnessv1.AgentFinished{State: harnessv1.AgentState_FAILED, Error: leak}),
		agentEvent("main", 3, &harnessv1.Hook{Name: "PreToolUse", Error: leak}),
		agentEvent("main", 4, &harnessv1.ProviderError{StatusCode: 401, Message: leak}),
		agentEvent("main", 5, &harnessv1.Message{Text: leak}),
	} {
		c.add(m, newLabScrubber([]byte(splitSecret)))
	}
	s := c.summary()
	if s.FinalAnswer != "leak [redacted]" {
		t.Errorf("final answer = %q, want the credential redacted", s.FinalAnswer)
	}
	if len(s.Errors) != 5 {
		t.Fatalf("errors = %q, want 5", s.Errors)
	}
	for _, e := range s.Errors {
		if !strings.Contains(e, "leak [redacted]") || strings.Contains(rejoin(e), splitSecret) || strings.Contains(e, "\x00") {
			t.Errorf("error %q keeps the credential or a NUL", e)
		}
	}
}

// TestSessionScrubsSplitCredential: a NUL-split credential in agent
// output is removed from the stored events, the summary's final_answer and
// errors, and the log, and the runner's own fail text loses it too. Every
// stored byte, rejoined as a reader dropping NULs would, holds no
// credential, and the events are stored, not refused as jsonb refuses
// \u0000.
func TestSessionScrubsSplitCredential(t *testing.T) {
	t.Parallel()
	leak := "leak " + nulSplit(convSecret)
	plan := &sessionPlan{}
	rig := newConvRig(t, plan)
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		s.send(
			agentEvent("main", plan.next(), &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: promptID}),
			agentEvent("sub", plan.next(), &harnessv1.AgentStarted{ParentAgentId: "main", Name: "helper"}),
			agentEvent("main", plan.next(), &harnessv1.ToolFinished{ToolCallId: "t1", Status: harnessv1.ToolStatus_ERRORED, Error: leak}),
			agentEvent("sub", plan.next(), &harnessv1.AgentFinished{State: harnessv1.AgentState_FAILED, Error: leak}),
			agentEvent("main", plan.next(), &harnessv1.Hook{Name: "PreToolUse", Error: leak}),
			agentEvent("main", plan.next(), &harnessv1.ProviderError{StatusCode: 401, Message: leak}),
			agentEvent("main", plan.next(), &harnessv1.Message{Text: leak}),
			agentEvent("main", plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: promptID, Success: true}),
		)
	}
	r := rig.start(t, "hi")
	rig.waitCompleted(t, 1)
	r.fail("the runner's own error: " + leak)
	// The stored summary is scrubbed again as JSON, so read the counter
	// itself to pin fail's own scrub.
	r.mu.Lock()
	errs := r.counter.summary().Errors
	r.mu.Unlock()
	if last := errs[len(errs)-1]; last != "the runner's own error: leak [redacted]" {
		t.Errorf("fail recorded %q, want the credential redacted", last)
	}
	endBetweenTurns(t, r)
	waitDone(t, r)

	s := rig.store.lastSummary(t)
	if s.FinalAnswer != "leak [redacted]" {
		t.Errorf("final answer = %q, want the credential redacted", s.FinalAnswer)
	}
	var redacted int
	for _, e := range s.Errors {
		if strings.Contains(e, "leak [redacted]") {
			redacted++
		}
	}
	if redacted != 5 {
		t.Errorf("errors = %q, want 5 with the credential redacted (tool, agent, hook, provider, fail)", s.Errors)
	}
	rig.store.mu.Lock()
	var messages int
	for _, e := range rig.store.events {
		if strings.Contains(string(e.Event), `"text":"leak [redacted]"`) {
			messages++
		}
	}
	rig.store.mu.Unlock()
	if messages != 1 {
		t.Errorf("stored message events with the credential redacted = %d, want 1", messages)
	}
	if all := rig.store.everything() + rig.logs.String(); strings.Contains(rejoin(strings.ReplaceAll(all, `\u0000`, "")), convSecret) {
		t.Error("a stored byte or log line holds the credential once NULs are dropped")
	}
}

// TestSessionStoresEventsWithNUL: an event with a NUL anywhere is
// stored without it rather than refused, as Postgres jsonb refuses
// \u0000 (the fake store refuses it the same way), losing its batch.
func TestSessionStoresEventsWithNUL(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{}
	rig := newConvRig(t, plan)
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		s.send(
			agentEvent("main", plan.next(), &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: promptID}),
			agentEvent("main", plan.next(), &harnessv1.Message{Text: "a\x00b"}),
			agentEvent("main", plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: promptID, Success: true}),
		)
	}
	r := rig.start(t, "hi")
	rig.waitCompleted(t, 1)
	r.requestStop()
	waitDone(t, r)
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	var found bool
	for _, e := range rig.store.events {
		found = found || strings.Contains(string(e.Event), `"text":"ab"`)
	}
	if !found {
		t.Errorf("the message event was not stored without its NUL: %d events", len(rig.store.events))
	}
	if rig.store.nulRefused != 0 {
		t.Errorf("the store refused %d writes holding a NUL", rig.store.nulRefused)
	}
}
