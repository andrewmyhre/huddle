package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// unattendedCaps is the Hello of a harness that runs unattended sessions
// and structured turns.
func unattendedCaps() *harnessv1.Capabilities {
	return &harnessv1.Capabilities{Unattended: true, StructuredOutput: true}
}

// startUnattended starts a session whose row has unattended set, with
// first as its first message and schema (nil: unstructured).
func (rig *convRig) startUnattended(t *testing.T, unattended bool, first string, schema *outputSchema, opts ...func(*sqlc.Session)) *sessionRun {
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
	row := sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1, Unattended: unattended}
	for _, o := range opts {
		o(&row)
	}
	r, err := rig.runner.startSession(row, p, first, schema)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// singleReply makes startUnattended's row single-reply (IMM-2222).
func singleReply(row *sqlc.Session) { row.SingleReply = true }

// finished is whether r has finished, without waiting.
func finished(r *sessionRun) bool {
	select {
	case <-r.finished:
		return true
	default:
		return false
	}
}

// waitSettled waits until r has finished or its last stored status is
// idle, whichever comes first, so a test can assert which one it was
// rather than time out on the wrong one.
func (rig *convRig) waitSettled(t *testing.T, r *sessionRun) {
	t.Helper()
	waitUntil(t, "the session to finish or go idle", func() bool {
		if finished(r) {
			return true
		}
		s := rig.store.statusList()
		return len(s) > 0 && s[len(s)-1] == SessionIdle
	})
}

// kinds is the kinds of every stored event, in order.
func (f *fakeConvStore) kinds() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.events))
	for i, e := range f.events {
		out[i] = e.Kind
	}
	return out
}

// lastTurnCompleted is the last stored turn_completed event, decoded.
func (f *fakeConvStore) lastTurnCompleted(t *testing.T) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.events) - 1; i >= 0; i-- {
		if f.events[i].Kind != "turn_completed" {
			continue
		}
		var v struct {
			AgentEvent struct {
				TurnCompleted map[string]any `json:"turn_completed"`
			} `json:"agent_event"`
		}
		if err := json.Unmarshal(f.events[i].Event, &v); err != nil {
			t.Fatal(err)
		}
		return v.AgentEvent.TurnCompleted
	}
	t.Fatal("no turn_completed stored")
	return nil
}

// completion is the one stored message completion.
func (f *fakeConvStore) completion(t *testing.T) sqlc.CompleteSessionMessageParams {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.complete) != 1 {
		t.Fatalf("%d completions stored, want 1", len(f.complete))
	}
	return f.complete[0]
}

// TestUnattendedEnv: an unattended session's harness runs with
// HUDDLE_UNATTENDED and without HUDDLE_ASK_PERMISSION, an attended one the
// other way round.
func TestUnattendedEnv(t *testing.T) {
	t.Parallel()
	for _, unattended := range []bool{true, false} {
		plan := &sessionPlan{}
		rig := newConvRig(t, plan)
		rig.launcher.caps = unattendedCaps()
		r := rig.startUnattended(t, unattended, "hello", nil)
		rig.waitCompleted(t, 1)
		env := rig.launcher.sessions[0].spec.Env
		_, ask := env[AskPermissionEnv]
		got, set := env[UnattendedEnv]
		if unattended && (!set || got != "1" || ask) {
			t.Errorf("unattended env: %s=%q (set %v), %s set %v; want 1 and unset", UnattendedEnv, got, set, AskPermissionEnv, ask)
		}
		if !unattended && (set || !ask) {
			t.Errorf("attended env: %s set %v, %s set %v; want unset and set", UnattendedEnv, set, AskPermissionEnv, ask)
		}
		if r.unattended != unattended {
			t.Errorf("run unattended = %v, want %v", r.unattended, unattended)
		}
	}
}

// TestUnattendedTextAnswer: a "run ls" message answered in text, as a
// model with no tools does, completes as it would in any session,
// with no tool_started stored.
func TestUnattendedTextAnswer(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{}
	rig := newConvRig(t, plan)
	rig.launcher.caps = unattendedCaps()
	rig.startUnattended(t, true, "run `ls` and report the output", nil)
	rig.waitCompleted(t, 1)
	c := rig.store.completion(t)
	if !c.Success.Bool || c.Failure != "" || c.Reply != "answer 1" {
		t.Errorf("completion = success %v failure %q reply %q; want a success with the text", c.Success.Bool, c.Failure, c.Reply)
	}
	for _, k := range rig.store.kinds() {
		if k == "tool_started" || k == "permission_requested" || k == "question_asked" {
			t.Errorf("stored a %s event", k)
		}
	}
}

// TestUnattendedToolAttemptFailsTheTurn: a turn that attempts a tool fails
// with unattended_tool and the reason, even though the harness completed it
// as a success, on the stored message and the stored event alike; the
// session goes on (idle), and in an attended session the same
// turn succeeds.
func TestUnattendedToolAttemptFailsTheTurn(t *testing.T) {
	t.Parallel()
	for _, unattended := range []bool{true, false} {
		plan := &sessionPlan{tools: map[int]int{1: 1}}
		rig := newConvRig(t, plan)
		rig.launcher.caps = unattendedCaps()
		rig.startUnattended(t, unattended, "run ls", nil)
		rig.waitCompleted(t, 1)
		c := rig.store.completion(t)
		ev := rig.store.lastTurnCompleted(t)
		if unattended {
			if c.Success.Bool || c.Failure != failureUnattendedTool || c.Error != unattendedToolReason || c.Reply != "" {
				t.Errorf("unattended completion = success %v failure %q error %q reply %q; want unattended_tool", c.Success.Bool, c.Failure, c.Error, c.Reply)
			}
			if ev["success"] == true || ev["failure"] != "TURN_FAILURE_UNATTENDED_TOOL" || ev["error"] != unattendedToolReason {
				t.Errorf("unattended stored event = %v, want it failed with unattended_tool", ev)
			}
		} else if !c.Success.Bool || c.Failure != "" {
			t.Errorf("attended completion = success %v failure %q, want a success", c.Success.Bool, c.Failure)
		}
		waitUntil(t, "idle status", func() bool {
			s := rig.store.statusList()
			return len(s) > 0 && s[len(s)-1] == SessionIdle
		})
	}
}

// TestUnattendedStructuredTurn: a structured turn works unattended, its own
// StructuredOutput call no tool attempt, and its value is stored.
func TestUnattendedStructuredTurn(t *testing.T) {
	t.Parallel()
	schema, err := parseOutputSchema(json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`))
	if err != nil {
		t.Fatal(err)
	}
	value, err := structpb.NewValue(map[string]any{"answer": "forty-two"})
	if err != nil {
		t.Fatal(err)
	}
	rig := newConvRig(t, &sessionPlan{})
	rig.launcher.caps = unattendedCaps()
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		s.send(
			agentEvent("main", 1, &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: promptID}),
			agentEvent("main", 2, &harnessv1.ToolStarted{ToolCallId: "so", Name: structuredOutputTool}),
			agentEvent("main", 3, &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: promptID, Success: true, StructuredOutput: value}),
		)
	}
	rig.startUnattended(t, true, "give me json", schema)
	rig.waitCompleted(t, 1)
	c := rig.store.completion(t)
	if !c.Success.Bool || c.Failure != "" || string(c.StructuredOutput) != `{"answer":"forty-two"}` {
		t.Errorf("completion = success %v failure %q value %s; want the structured value", c.Success.Bool, c.Failure, c.StructuredOutput)
	}
}

// TestUnattendedAskStopsTheSession: a PermissionRequested or a
// QuestionAsked from an unattended session's harness is never stored;
// the open turn is stored as failed with unattended_tool, and the
// session is stopped as failed.
func TestUnattendedAskStopsTheSession(t *testing.T) {
	t.Parallel()
	for name, ask := range map[string]*harnessv1.FromHarness{
		"permission": {Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: &harnessv1.AgentEvent{AgentId: "main", Seq: 2,
			Kind: &harnessv1.AgentEvent_PermissionRequested{PermissionRequested: &harnessv1.PermissionRequested{RequestId: "r1", ToolCallId: "t1", ToolName: "Bash"}}}}},
		"question": {Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: &harnessv1.AgentEvent{AgentId: "main", Seq: 2,
			Kind: &harnessv1.AgentEvent_QuestionAsked{QuestionAsked: &harnessv1.QuestionAsked{RequestId: "q1"}}}}},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newConvRig(t, &sessionPlan{})
			rig.launcher.caps = unattendedCaps()
			rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
				s.send(
					agentEvent("main", 1, &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: promptID}),
					ask,
				)
			}
			r := rig.startUnattended(t, true, "hello", nil)
			rig.waitSettled(t, r)
			// The run stores the failed turn, which reads as idle, and only
			// then stops itself, so idle alone is not the end (IMM-2544:
			// on a loaded node waitSettled returned in that gap).
			if !pollFor(loadFactor*5*time.Second, func() bool { return finished(r) }) {
				t.Fatalf("the session went idle after an ask (statuses %v), want it stopped", rig.store.statusList())
			}
			c := rig.store.completion(t)
			if c.Success.Bool || c.Failure != failureUnattendedTool || c.Error != unattendedAskReason || c.TurnID != "turn-1" {
				t.Errorf("completion = success %v failure %q error %q turn %q; want unattended_tool with the ask reason", c.Success.Bool, c.Failure, c.Error, c.TurnID)
			}
			for _, k := range rig.store.kinds() {
				if k == "permission_requested" || k == "question_asked" {
					t.Errorf("stored a %s event", k)
				}
			}
			if ev := rig.store.lastTurnCompleted(t); ev["failure"] != "TURN_FAILURE_UNATTENDED_TOOL" {
				t.Errorf("stored completion event = %v, want unattended_tool", ev)
			}
			if s := rig.store.statusList(); s[len(s)-1] != SessionFailed {
				t.Errorf("statuses = %v, want failed last", s)
			}
			if sum := rig.store.lastSummary(t); !strings.Contains(strings.Join(sum.Errors, "|"), unattendedAskReason) {
				t.Errorf("summary errors = %v, want the ask reason", sum.Errors)
			}
			if rig.launcher.sessions[0].stopCount() == 0 {
				t.Error("the harness was not stopped")
			}
		})
	}
}

// TestUnattendedNeedsTheCapability: a harness whose Hello does not
// advertise unattended is stopped before any message is sent, and the
// session fails with the reason.
func TestUnattendedNeedsTheCapability(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	rig.launcher.caps = &harnessv1.Capabilities{StructuredOutput: true, PermissionRequests: true}
	r := rig.startUnattended(t, true, "hello", nil)
	// Whichever comes first: the run finishing, or a message being sent.
	sent := func() []string {
		rig.launcher.mu.Lock()
		defer rig.launcher.mu.Unlock()
		if len(rig.launcher.sessions) == 0 {
			return nil
		}
		return rig.launcher.sessions[0].promptList()
	}
	waitUntil(t, "the run to finish or a message to be sent", func() bool { return finished(r) || len(sent()) > 0 })
	if p := sent(); len(p) != 0 {
		t.Fatalf("prompts sent = %v, want none", p)
	}
	if s := rig.store.statusList(); s[len(s)-1] != SessionFailed {
		t.Errorf("statuses = %v, want failed last", s)
	}
	if sum := rig.store.lastSummary(t); !strings.Contains(strings.Join(sum.Errors, "|"), unattendedUnsupportedReason) {
		t.Errorf("summary errors = %v, want the reason", sum.Errors)
	}
	if k := rig.store.kinds(); len(k) == 0 || k[0] != "hello" {
		t.Errorf("stored kinds = %v, want the hello kept", k)
	}
}

// TestAttendedDropsUnattendedFailure: an attended session never keeps
// TURN_FAILURE_UNATTENDED_TOOL from a harness, as for any failure Huddle
// does not accept from one.
func TestAttendedDropsUnattendedFailure(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		s.send(agentEvent("main", 1, &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: promptID, Error: "x",
			Failure: harnessv1.TurnFailure_TURN_FAILURE_UNATTENDED_TOOL}))
	}
	rig.startUnattended(t, false, "hello", nil)
	rig.waitCompleted(t, 1)
	if c := rig.store.completion(t); c.Success.Bool || c.Failure != "" || c.Error != "x" {
		t.Errorf("completion = success %v failure %q error %q; want a plain failure", c.Success.Bool, c.Failure, c.Error)
	}
}

// TestUnattendedCreateAPI: POST .../conversations with unattended true
// stores it and answers it on the session, and its harness runs
// unattended; a follow-up runs the same way, and a follow-up message
// cannot ask for unattended (the message body has no such field), nor a
// create leave it out and get it.
func TestUnattendedCreateAPI(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{}
	rig := newConvAPIRig(t, plan)
	rig.launcher.caps = unattendedCaps()
	body, _ := json.Marshal(map[string]any{"provider_id": rig.provider, "model": "claude-test", "message": "run ls", "unattended": true})
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), string(body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	var out ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	c := out.Body.Conversation
	if !c.Unattended {
		t.Errorf("created session unattended = false, want true")
	}
	got := rig.waitTurns(t, c.ID, 1)
	if !got.Body.Conversation.Unattended {
		t.Errorf("GET unattended = false, want true")
	}
	env := rig.launcher.sessions[0].spec.Env
	if env[UnattendedEnv] != "1" || env[AskPermissionEnv] != "" {
		t.Errorf("env %s=%q %s=%q, want 1 and unset", UnattendedEnv, env[UnattendedEnv], AskPermissionEnv, env[AskPermissionEnv])
	}
	b, _ := json.Marshal(map[string]any{"message": "again", "unattended": true})
	if rec := rig.do(t, http.MethodPost, convPath(ConversationMessagesPath, rig.project, c.ID), string(b)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("follow-up with unattended = %d, want 422: %s", rec.Code, rec.Body)
	}

	plain := rig.create(t, "hello")
	if plain.Unattended {
		t.Error("a create without unattended is unattended")
	}
}

// TestUnattendedStructuredToolAttempt: a structured turn that attempts a
// tool fails like any other, its value dropped from the message and the
// stored event, so a client never reads a reply made around a refused tool.
func TestUnattendedStructuredToolAttempt(t *testing.T) {
	t.Parallel()
	schema, err := parseOutputSchema(json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`))
	if err != nil {
		t.Fatal(err)
	}
	value, err := structpb.NewValue(map[string]any{"answer": "forty-two"})
	if err != nil {
		t.Fatal(err)
	}
	rig := newConvRig(t, &sessionPlan{})
	rig.launcher.caps = unattendedCaps()
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		s.send(
			agentEvent("main", 1, &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: promptID}),
			agentEvent("main", 2, &harnessv1.ToolStarted{ToolCallId: "b", Name: "Bash"}),
			agentEvent("main", 3, &harnessv1.ToolStarted{ToolCallId: "so", Name: structuredOutputTool}),
			agentEvent("main", 4, &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: promptID, Success: true, StructuredOutput: value}),
		)
	}
	rig.startUnattended(t, true, "give me json", schema)
	rig.waitCompleted(t, 1)
	c := rig.store.completion(t)
	if c.Success.Bool || c.Failure != failureUnattendedTool || c.StructuredOutput != nil {
		t.Errorf("completion = success %v failure %q value %s; want unattended_tool and no value", c.Success.Bool, c.Failure, c.StructuredOutput)
	}
	if ev := rig.store.lastTurnCompleted(t); ev["structured_output"] != nil || ev["failure"] != "TURN_FAILURE_UNATTENDED_TOOL" {
		t.Errorf("stored event = %v, want unattended_tool and no structured_output", ev)
	}
}

// TestUnattendedSingleReplyViolationFails: an unattended single-reply
// session whose one turn fails for an ask or a tool attempt ends
// failed, not stopped, though that turn completed; one whose turn
// completes cleanly ends stopped, as any single-reply session does.
// An ask after the turn completed fails it too, though there is no turn
// left to fail.
func TestUnattendedSingleReplyViolationFails(t *testing.T) {
	t.Parallel()
	ask := &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: &harnessv1.AgentEvent{AgentId: "main", Seq: 2,
		Kind: &harnessv1.AgentEvent_QuestionAsked{QuestionAsked: &harnessv1.QuestionAsked{RequestId: "q1"}}}}}
	for name, c := range map[string]struct {
		events func(promptID string) []*harnessv1.FromHarness
		want   string
	}{
		"ask": {func(id string) []*harnessv1.FromHarness {
			return []*harnessv1.FromHarness{
				agentEvent("main", 1, &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: id}),
				ask,
			}
		}, SessionFailed},
		"tool": {func(id string) []*harnessv1.FromHarness {
			return []*harnessv1.FromHarness{
				agentEvent("main", 1, &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: id}),
				agentEvent("main", 2, &harnessv1.ToolStarted{ToolCallId: "b", Name: "Bash"}),
				agentEvent("main", 3, &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: id, Success: true}),
			}
		}, SessionFailed},
		// The turn completed cleanly, then the harness asked: no turn is
		// open to fail, and the ask still ends it failed.
		"ask after the reply": {func(id string) []*harnessv1.FromHarness {
			return []*harnessv1.FromHarness{
				agentEvent("main", 1, &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: id}),
				agentEvent("main", 3, &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: id, Success: true}),
				ask,
			}
		}, SessionFailed},
		"clean": {func(id string) []*harnessv1.FromHarness {
			return []*harnessv1.FromHarness{
				agentEvent("main", 1, &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: id}),
				agentEvent("main", 2, &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: id, Success: true}),
			}
		}, SessionStopped},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newConvRig(t, &sessionPlan{})
			rig.launcher.caps = unattendedCaps()
			rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) { s.send(c.events(promptID)...) }
			r := rig.startUnattended(t, true, "hello", nil, singleReply)
			waitDone(t, r)
			if done := rig.store.completion(t); name != "ask after the reply" && c.want == SessionFailed && done.Failure != failureUnattendedTool {
				t.Errorf("completion failure = %q, want unattended_tool", done.Failure)
			}
			if s := rig.store.statusList(); s[len(s)-1] != c.want {
				t.Errorf("statuses = %v, want %s last", s, c.want)
			}
		})
	}
}

// TestUnattendedStructuredOutputExemption: StructuredOutput is the turn's
// reply, not a tool attempt, only from a root agent in a turn with an
// output schema. Without a schema, or from a sub-agent, it fails the turn
// with unattended_tool like any other tool.
func TestUnattendedStructuredOutputExemption(t *testing.T) {
	t.Parallel()
	schema, err := parseOutputSchema(json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`))
	if err != nil {
		t.Fatal(err)
	}
	value, err := structpb.NewValue(map[string]any{"answer": "forty-two"})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		schema *outputSchema
		agent  string
		fails  bool
	}{
		"root with a schema":    {schema, "main", false},
		"root without schema":   {nil, "main", true},
		"sub-agent with schema": {schema, "sub", true},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newConvRig(t, &sessionPlan{})
			rig.launcher.caps = unattendedCaps()
			rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
				tc := &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: promptID, Success: true}
				if c.schema != nil {
					tc.StructuredOutput = value
				}
				s.send(
					agentEvent("main", 1, &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: promptID}),
					agentEvent("sub", 2, &harnessv1.AgentStarted{ParentAgentId: "main", Name: "helper"}),
					agentEvent(c.agent, 3, &harnessv1.ToolStarted{ToolCallId: "so", Name: structuredOutputTool}),
					agentEvent("main", 4, tc),
				)
			}
			rig.startUnattended(t, true, "give me json", c.schema)
			rig.waitCompleted(t, 1)
			done := rig.store.completion(t)
			if c.fails && (done.Success.Bool || done.Failure != failureUnattendedTool) {
				t.Errorf("completion = success %v failure %q, want unattended_tool", done.Success.Bool, done.Failure)
			}
			if !c.fails && (!done.Success.Bool || done.Failure != "") {
				t.Errorf("completion = success %v failure %q, want a success", done.Success.Bool, done.Failure)
			}
		})
	}
}

// TestUnattendedFoldedMessageFailsWithItsTurn: a follow-up folded into an
// unattended turn (IMM-2209) shares that turn, so when the turn attempts a
// tool, or its harness asks a person, the folded message fails with
// unattended_tool too rather than taking the reply made around the
// refused call.
func TestUnattendedFoldedMessageFailsWithItsTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ask  bool
		want string
	}{
		{"tool after the fold", false, unattendedToolReason},
		{"ask after the fold", true, unattendedAskReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newConvRig(t, &sessionPlan{})
			caps := unattendedCaps()
			caps.PromptConsumed = true
			rig.launcher.caps = caps
			// Set in onPrompt; read in onStop, after the ask onPrompt sent.
			first, second := "", ""
			rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
				if first == "" {
					first = promptID
					s.send(
						agentEvent("main", 1, &harnessv1.PromptConsumed{PromptId: promptID}),
						agentEvent("main", 2, &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: promptID}),
					)
					return
				}
				// Folded into turn-1 between tool rounds, then the turn
				// breaks the rule.
				second = promptID
				s.send(agentEvent("main", 3, &harnessv1.PromptConsumed{PromptId: promptID}))
				if tc.ask {
					s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: &harnessv1.AgentEvent{AgentId: "main", Seq: 4,
						Kind: &harnessv1.AgentEvent_PermissionRequested{PermissionRequested: &harnessv1.PermissionRequested{RequestId: "r1", ToolCallId: "t1", ToolName: "Bash"}}}}})
					return
				}
				s.send(
					agentEvent("main", 4, &harnessv1.ToolStarted{ToolCallId: "b", Name: "Bash"}),
					agentEvent("main", 5, &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: first, Success: true}),
					agentEvent("main", 6, &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: promptID, Success: true}),
				)
			}
			if tc.ask {
				// The folded message's own completion comes from the harness
				// failing what it holds as it stops, as the Claude harness's
				// stop() does (TURN_FAILURE_STOPPED).
				rig.launcher.onStop = func(s *fakeLabSession) {
					s.send(agentEvent("main", 7, &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: second, Success: false,
						Error: "The session stopped before this message finished", Failure: harnessv1.TurnFailure_TURN_FAILURE_STOPPED}))
				}
			}
			r := rig.startUnattended(t, true, "first", nil)
			waitUntil(t, "turn-1 started", func() bool { rig.store.mu.Lock(); defer rig.store.mu.Unlock(); return len(rig.store.starts) == 1 })
			if _, err := r.sendPrompt(t.Context(), "and also this", "u1", nil); err != nil {
				t.Fatal(err)
			}
			rig.waitCompleted(t, 2)
			rig.store.mu.Lock()
			got := append([]sqlc.CompleteSessionMessageParams(nil), rig.store.complete...)
			rig.store.mu.Unlock()
			for _, c := range got {
				if c.Success.Bool || c.Failure != failureUnattendedTool || c.TurnID != "turn-1" {
					t.Errorf("message %d completion = success %v failure %q turn %q; want unattended_tool in turn-1", c.N, c.Success.Bool, c.Failure, c.TurnID)
				}
				if c.N == 2 && c.Error != tc.want {
					t.Errorf("folded message error = %q, want %q", c.Error, tc.want)
				}
			}
		})
	}
}
