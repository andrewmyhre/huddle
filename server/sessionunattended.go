package server

import (
	"google.golang.org/protobuf/proto"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Unattended sessions (IMM-2217). A session created with
// unattended set runs its harness with UnattendedEnv instead of
// AskPermissionEnv: the Claude harness then starts every query with no
// tools, MCP servers, sub-agents or skills, takes prompts as written, and
// denies rather than asks (harnesses/claude/src/runner.ts,
// RunnerOptions.unattended). The server does not take the harness's word
// for it:
//
//   - the harness's Hello must advertise Capabilities.unattended, or the
//     session is stopped before any message is sent;
//   - a PermissionRequested or QuestionAsked is never stored or shown: the
//     open turn is completed as failed with TURN_FAILURE_UNATTENDED_TOOL and
//     the session is stopped, since nobody is there to answer;
//   - a ToolStarted for any tool but the structured reply's own (named
//     StructuredOutput, from a root agent, in a turn with an output schema)
//     marks the open turn, whose TurnCompleted is then stored as failed with
//     TURN_FAILURE_UNATTENDED_TOOL, whatever the harness said.

// UnattendedEnv is the harness env that runs a session unattended
// (harnesses/claude/src/runner.ts, UNATTENDED_ENV).
const UnattendedEnv = "HUDDLE_UNATTENDED"

// structuredOutputTool is the tool the Claude harness's SDK adds to a
// structured query for the reply itself (runner.ts, STRUCTURED_OUTPUT_TOOL):
// calling it is how a structured turn answers, not a tool attempt.
const structuredOutputTool = "StructuredOutput"

// failureUnattendedTool is session_messages.failure for
// TURN_FAILURE_UNATTENDED_TOOL (migration 000021).
const failureUnattendedTool = "unattended_tool"

// Reasons an unattended session's turn or launch fails.
const (
	unattendedToolReason        = "the conversation is unattended, and the agent attempted a tool; it runs no tools, so the turn failed"
	unattendedAskReason         = "the conversation is unattended, and the harness asked a person for a decision or an answer; nobody is there to answer, so the turn failed and the conversation was stopped"
	unattendedUnsupportedReason = "the conversation is unattended, but its harness does not support running unattended (its Hello did not advertise unattended), so it was stopped before any message was sent"
)

// screenUnattended is what an unattended run does with m before recording
// it: it reports true when m was dealt with here (recorded or dropped, and
// the session stopped through fatal), so the caller handles it no
// further. A tool attempt only marks the open turn and reports false.
func (r *sessionRun) screenUnattended(m *harnessv1.FromHarness, fatal func(msg, reason string)) bool {
	if !r.unattended {
		return false
	}
	if h := m.GetHello(); h != nil {
		if h.GetCapabilities().GetUnattended() {
			return false
		}
		r.record(m)
		fatal(unattendedUnsupportedReason, "")
		return true
	}
	ev := m.GetAgentEvent()
	switch {
	case ev.GetPermissionRequested() != nil, ev.GetQuestionAsked() != nil:
		r.mu.Lock()
		r.unattendedViolated = true
		if i := r.openPromptLocked(); i >= 0 {
			r.markTurnLocked(r.prompts[i].turnID, unattendedAskReason)
		}
		r.mu.Unlock()
		if done := r.failOpenTurnUnattended(ev); done != nil {
			r.record(done)
		}
		fatal(unattendedAskReason, "")
		return true
	case ev.GetToolStarted() != nil:
		r.mu.Lock()
		if i := r.openPromptLocked(); i >= 0 && !r.structuredReplyLocked(i, ev) {
			r.toolAttempted[r.prompts[i].id] = true
			r.markTurnLocked(r.prompts[i].turnID, unattendedToolReason)
		}
		r.mu.Unlock()
	}
	return false
}

// markTurnLocked notes that turn broke the unattended rule, for why (the
// latest reason, so an ask that stops the run wins): every message
// completed in that turn then fails
// (settleUnattended), including one folded into it after the open message
// (IMM-2209). A turn with no id yet is not noted; its open message still
// is, by prompt id. r.mu must be held.
func (r *sessionRun) markTurnLocked(turn, why string) {
	if turn == "" {
		return
	}
	r.turnViolated[turn] = why
}

// structuredReplyLocked is whether ev, a ToolStarted in prompt i's turn,
// is the structured reply itself rather than a tool attempt: the tool is
// StructuredOutput, prompt i has an output schema, and ev's agent is a root
// agent (a sub-agent's StructuredOutput is not the turn's reply). r.mu must
// be held.
func (r *sessionRun) structuredReplyLocked(i int, ev *harnessv1.AgentEvent) bool {
	return ev.GetToolStarted().GetName() == structuredOutputTool &&
		r.prompts[i].schema != nil &&
		!r.counter.subAgents[ev.GetAgentId()]
}

// failOpenTurnUnattended is a TurnCompleted failing the open turn with
// TURN_FAILURE_UNATTENDED_TOOL, on ev's agent, or nil when no turn is open.
func (r *sessionRun) failOpenTurnUnattended(ev *harnessv1.AgentEvent) *harnessv1.FromHarness {
	r.mu.Lock()
	i := r.openPromptLocked()
	var id, turn string
	if i >= 0 {
		id, turn = r.prompts[i].id, r.prompts[i].turnID
	}
	r.mu.Unlock()
	if i < 0 {
		return nil
	}
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: &harnessv1.AgentEvent{
		AgentId: ev.GetAgentId(), Seq: ev.GetSeq(), At: ev.GetAt(),
		Kind: &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: &harnessv1.TurnCompleted{
			TurnId: turn, PromptId: id, Success: false, Error: unattendedAskReason,
			Failure: harnessv1.TurnFailure_TURN_FAILURE_UNATTENDED_TOOL,
		}},
	}}}
}

// openPromptLocked is the index of the message whose turn is open, or -1:
// the first the agent took in that has not completed. Messages folded
// into a running turn (IMM-2209) come after the one it opened for, so this
// is that one; markTurnLocked covers the rest. r.mu must be held.
func (r *sessionRun) openPromptLocked() int {
	for i := range r.prompts {
		if !r.prompts[i].queued && !r.prompts[i].done {
			return i
		}
	}
	return -1
}

// settleUnattended is tc, already settled (settleStructuredTurn), as an
// unattended run stores it: failed with TURN_FAILURE_UNATTENDED_TOOL when
// its turn attempted a tool or it carries that failure already (the run's
// own completion for an ask), and as it is otherwise. An attended run
// never keeps TURN_FAILURE_UNATTENDED_TOOL: settleStructuredTurn drops it.
// tc itself is never modified.
func (r *sessionRun) settleUnattended(tc *harnessv1.TurnCompleted, s settledTurn) settledTurn {
	if !r.unattended {
		return s
	}
	r.mu.Lock()
	attempted := r.toolAttempted[tc.GetPromptId()]
	turnWhy := ""
	if t := tc.GetTurnId(); t != "" {
		turnWhy = r.turnViolated[t]
	}
	r.mu.Unlock()
	own := tc.GetFailure() == harnessv1.TurnFailure_TURN_FAILURE_UNATTENDED_TOOL && !tc.GetSuccess()
	if !attempted && !own && turnWhy == "" {
		return s
	}
	r.mu.Lock()
	r.unattendedViolated = true
	r.mu.Unlock()
	out := proto.Clone(s.tc).(*harnessv1.TurnCompleted)
	out.Success = false
	out.Failure = harnessv1.TurnFailure_TURN_FAILURE_UNATTENDED_TOOL
	out.StructuredOutput = nil
	switch {
	case own:
	case attempted || turnWhy == "":
		out.Error = unattendedToolReason
	default:
		// A message folded into a turn that broke the rule (IMM-2209).
		out.Error = turnWhy
	}
	return settledTurn{tc: out}
}
