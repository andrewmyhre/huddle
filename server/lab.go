package server

import (
	"context"
	"encoding/json"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/state"
)

// The harness vocabulary the sessions share: a harness kind, how it
// starts (LabHarness), the session and launcher seams over the hub, the
// live view types the API serves and the config a plan checks. The harness
// lab (IMM-2056) that first used them was removed by IMM-2560; the names
// stayed because they are on the wire (OpenAPI schemas, the Go client) and
// in every session test.
//
// Provider credentials are decrypted by the planner (harnessplan.go),
// handed to the harness in its env, and never leave the server: every event,
// error and view a session stores or serves has the credential scrubbed
// out first (labScrubber).

// LabHarnessClaude is the Claude Agent SDK harness kind, the only one built
// so far (harnesses/claude).
const LabHarnessClaude = "claude-agent-sdk"

// LabHarness is how a harness kind is started: Image for the kubernetes
// driver, Command for the local one. A kind with neither cannot run.
type LabHarness struct {
	Image   string
	Command []string
}

// LabSession is the part of a hub session a session uses. *hub.Session
// satisfies it.
type LabSession interface {
	View() state.View
	Events() <-chan *harnessv1.FromHarness
	EventsErr() error
	// Prompt sends one prompt; hub.WithOutputSchema asks for a structured
	// reply (IMM-2191).
	Prompt(ctx context.Context, promptID, text string, opts ...hub.PromptOption) error
	Stop(ctx context.Context) error
	Done() <-chan struct{}
}

// LabLauncher starts a harness for a session.
type LabLauncher interface {
	Launch(ctx context.Context, spec runtime.Spec) (LabSession, error)
}

// HubLauncher launches sessions through h.
func HubLauncher(h *hub.Hub) LabLauncher { return hubLauncher{h} }

type hubLauncher struct{ h *hub.Hub }

func (l hubLauncher) Launch(ctx context.Context, spec runtime.Spec) (LabSession, error) {
	s, err := l.h.Launch(ctx, spec)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// LiveHarnesses names the session's harnesses the hub's driver still has
// (hub.Hub.LiveHarnesses), for the session runner's resume guard.
func (l hubLauncher) LiveHarnesses(ctx context.Context, sessionID string) ([]string, error) {
	return l.h.LiveHarnesses(ctx, sessionID)
}

// LiveHarnessSessions maps every session with a live harness to its
// harnesses in one driver call (hub.Hub.LiveHarnessSessions), for a bulk
// delete's check (IMM-2449).
func (l hubLauncher) LiveHarnessSessions(ctx context.Context) (map[string][]string, bool, error) {
	return l.h.LiveHarnessSessions(ctx)
}

// LabPrompt is one prompt sent in a run.
type LabPrompt struct {
	N           int        `json:"n" doc:"1-based position in the run."`
	PromptID    string     `json:"prompt_id" doc:"The prompt id the harness was sent."`
	Prompt      string     `json:"prompt"`
	SentAt      time.Time  `json:"sent_at"`
	TurnID      string     `json:"turn_id" doc:"The harness's turn for this prompt, as its TurnStarted and TurnCompleted events carry it; empty until the turn is seen."`
	CompletedAt *time.Time `json:"completed_at" doc:"When its turn completed; null while in flight or if it never did."`
	Success     *bool      `json:"success" doc:"Whether its turn succeeded; null until it completes."`
	Queued      bool       `json:"queued" doc:"True while the prompt waits for a free slot of its provider's concurrency limit (IMM-2017); sent_at is then when it was accepted, and becomes when it was sent once it goes."`
	// author is a session message's created_by. Unexported, so it is
	// never in the wire shape.
	author string
	// A session message's structured output (IMM-2191), unexported for
	// the same reason: the schema it was sent with, its turn's structured
	// value, its turn's error and failure.
	outputSchema json.RawMessage
	temperature  *float64
	structured   json.RawMessage
	turnError    string
	failure      string
	// reply is a session message's reply text (IMM-2212).
	reply string
	// consumedAt is when the agent took a session's message in
	// (IMM-2209), zero until it did.
	consumedAt time.Time
	// fresh is a session message's (IMM-2221).
	fresh bool
	// attachments are a session message's attachments
	// (IMM-2220).
	attachments []storedAttachment
}

// LabRunSummary is what a run did over the whole session, counted from its
// events. Tokens are not reported yet (IMM-2065).
type LabRunSummary struct {
	WallTimeMS  int64    `json:"wall_time_ms" doc:"The time the harness spent on prompts: for each prompt, from it being sent to its turn completing (or the run ending), summed, in milliseconds; 0 if no prompt was sent."`
	TotalTimeMS int64    `json:"total_time_ms" doc:"From the run starting (before the harness launched) to it ending, in milliseconds."`
	Prompts     int      `json:"prompts" doc:"Prompts sent; a queued prompt is not counted until it is."`
	Turns       int      `json:"turns" doc:"TurnCompleted events, those of turns started without a prompt included."`
	ToolCalls   int      `json:"tool_calls" doc:"ToolStarted events."`
	SubAgents   int      `json:"sub_agents" doc:"AgentStarted events with a parent agent."`
	ErrorCount  int      `json:"error_count" doc:"Every error seen; errors lists at most the first 50."`
	Errors      []string `json:"errors" nullable:"false" doc:"Failed turns, errored tools, failed agents, hook errors, provider errors and the server's own errors (launch, prompt, a cap, the deadline, a cut-off event stream)."`
	FinalAnswer string   `json:"final_answer" doc:"The root agent's last message."`
	Events      int64    `json:"events" doc:"Events received."`
	Waiting     bool     `json:"waiting" doc:"True while the run waits for a free slot of its provider's concurrency limit (IMM-2017): before its harness launches, or with a follow-up queued. Always false once the run has ended."`
	EndReason   string   `json:"end_reason" enum:",stopped,idle_timeout,turn_cap,tool_cap,deadline,provider_errors" doc:"What ended the session, once something has: stopped (the user), idle_timeout (legacy: no longer written since IMM-2638; no prompt followed within the old idle timeout), turn_cap, tool_cap, deadline or provider_errors (max_provider_errors provider errors in a row within one turn; the last one is in errors). Empty while running, for a run that ended any other way (an error, the harness ending, a comparison's answer, a shutdown), and for runs stored before IMM-2102."`
}

// Why a session ended, as LabRunSummary.EndReason names it.
const (
	LabEndStopped     = "stopped"
	LabEndIdleTimeout = "idle_timeout"
	LabEndDeadline    = "deadline"
	// LabEndProviderErrors: the session's provider failed max_provider_errors
	// times in a row within one turn (IMM-2103).
	LabEndProviderErrors = "provider_errors"
)

// maxLabErrors bounds LabRunSummary.Errors.
const maxLabErrors = 50

// LabView is the live agent tree of a running run, from the hub's state
// machine (harness/state).
type LabView struct {
	Helloed        bool       `json:"helloed" doc:"Whether the harness has said Hello."`
	HarnessKind    string     `json:"harness_kind"`
	HarnessVersion string     `json:"harness_version"`
	Lost           bool       `json:"lost" doc:"Nothing has arrived for longer than the liveness timeout."`
	Stopping       bool       `json:"stopping" doc:"A stop has been accepted and the run has not ended yet (IMM-2263): a person's stop, the run cap, a lost or superseded harness. A shutdown between turns never sets it."`
	Gap            bool       `json:"gap" doc:"Some event is buffered waiting for a missing seq or an unknown parent."`
	Roots          []LabAgent `json:"roots" nullable:"false"`
}

// LabAgent is one agent of a LabView.
type LabAgent struct {
	ID               string    `json:"id"`
	ParentID         string    `json:"parent_id"`
	ParentToolCallID string    `json:"parent_tool_call_id"`
	Name             string    `json:"name"`
	Model            string    `json:"model"`
	Provider         string    `json:"provider"`
	State            string    `json:"state" doc:"STARTING, WORKING, IDLE, AWAITING_PERMISSION, STOPPED, FAILED or LOST."`
	Activity         string    `json:"activity"`
	Background       bool      `json:"background"`
	Terminal         bool      `json:"terminal"`
	Error            string    `json:"error"`
	TurnOpen         bool      `json:"turn_open"`
	LastMessage      string    `json:"last_message"`
	ProviderError    string    `json:"provider_error" doc:"The latest provider error since the agent last produced output or started a turn; empty while its provider is answering."`
	Cwd              string    `json:"cwd" doc:"The agent's working directory; empty when the harness has not reported one."`
	WorktreePath     string    `json:"worktree_path" doc:"The worktree the agent works in; empty when none is reported."`
	Tasks            []LabTask `json:"tasks" nullable:"false" doc:"The agent's task list, in creation order, completed tasks included."`
	// BackgroundTasks are the agent's live background work (IMM-2926).
	BackgroundTasks []BackgroundTask `json:"background_tasks" nullable:"false" doc:"The agent's live background tasks (IMM-2926): shell commands, monitors, workflows and background sub-agents it started and that have not ended, in the harness's order. An agent that ended its turn with one live is IDLE and still has work coming: the task's end may start a turn of its own. Empty when it has none, and always empty while the view is LOST or the agent ended."`
	Tools           []LabTool        `json:"tools" nullable:"false" doc:"The tools in flight."`
	// PermissionRequests are the agent's held tool calls (IMM-2011).
	PermissionRequests []LabPermissionRequest `json:"permission_requests" nullable:"false" doc:"Tool calls the agent is holding for a decision, in request order; empty when it holds none, and always empty while it is LOST or ended, when nothing can answer them."`
	// QuestionRequests are the agent's held questions (IMM-2015).
	QuestionRequests []LabQuestionRequest `json:"question_requests" nullable:"false" doc:"Questions the agent is holding for an answer, in request order; empty when it holds none, and always empty while it is LOST or ended, when nothing can answer them."`
	Children         []LabAgent           `json:"children" nullable:"false"`
	// SessionID is set on a sub-agent the parent dispatched (IMM-2899).
	SessionID string `json:"session_id,omitempty" required:"false" format:"uuid" doc:"Set on a sub-agent the session dispatched with dispatch_agent (IMM-2899): the session that runs it in its own pod, which is also this agent's id. Its turns and tool calls are that session's own event stream, not this session's. Absent on an agent the harness started in process."`
}

// BackgroundTask is one live background task of an agent (IMM-2926).
type BackgroundTask struct {
	ID          string    `json:"id" doc:"The harness's id for the task, stable while it runs."`
	Kind        string    `json:"kind" enum:"shell,monitor,agent,workflow,other" doc:"shell: a command run in the background; monitor: a watcher on a command's output; agent: a background sub-agent; workflow: a running workflow; other: any other kind the harness reports."`
	Description string    `json:"description" doc:"A short text for the task (Claude: the command or the task's own description), the session's credential redacted, at most 200 characters."`
	StartedAt   time.Time `json:"started_at" doc:"When the harness first saw the task live. Zero when it did not say."`
}

// LabTask is one task of a LabAgent's task list.
type LabTask struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
	Status  string `json:"status" doc:"TASK_STATUS_PENDING, TASK_STATUS_IN_PROGRESS or TASK_STATUS_COMPLETED."`
}

// LabTool is one in-flight tool call of a LabAgent.
type LabTool struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	InputSummary string `json:"input_summary"`
	Lost         bool   `json:"lost"`
}

// LabEvent is one stored event of a run.
type LabEvent struct {
	Seq        int64     `json:"seq" doc:"1-based arrival position within the run."`
	ReceivedAt time.Time `json:"received_at"`
	Kind       string    `json:"kind" doc:"hello, heartbeat, snapshot, or the agent event kind (agent_started, state_changed, tool_started, tool_finished, turn_started, turn_completed, message, agent_finished, hook, provider_error, compaction, workspace_changed, task_updated, progress, usage, thought, permission_requested, permission_resolved, question_asked, question_answered, prompt_consumed)."`
	Event      any       `json:"event" doc:"The FromHarness message as protobuf JSON, with proto field names."`
}

// LabConfig is one configuration of a comparison.
type LabConfig struct {
	Harness    string `json:"harness" enum:"claude-agent-sdk"`
	ProviderID string `json:"provider_id" format:"uuid"`
	Model      string `json:"model" minLength:"1" maxLength:"200"`
}
