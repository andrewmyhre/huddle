package client

import (
	"encoding/json"
	"fmt"
	"time"
)

// The typed events Watch delivers (IMM-2200). Each is one kind of stored
// event, decoded from the protobuf JSON the server stores (the FromHarness
// message of proto/huddle/harness/v1/harness.proto, with proto field
// names). The client keeps its own types rather than importing the
// generated protobuf package, so it stays standard library only.
//
// Enum fields are an Enum: the proto enum's name verbatim, such as "IDLE",
// "DENIED" or "HOOK_CATEGORY_TURN"; an unspecified enum is "". The one
// exception is TurnCompleted.Failure, a string holding the client's
// Failure constants, as SessionMessage.Failure does.

// Enum is a proto enum value by its name, such as "IDLE". protojson writes
// a value its encoder has no name for (one newer than the server's proto)
// as a number; Enum reads that as "UNKNOWN_<n>", so a new enum value never
// stops a Watch.
type Enum string

// UnmarshalJSON reads a name, or a number as "UNKNOWN_<n>".
func (e *Enum) UnmarshalJSON(b []byte) error {
	if isNull(b) {
		return nil
	}
	var name string
	if err := json.Unmarshal(b, &name); err == nil {
		*e = Enum(name)
		return nil
	}
	var n int64
	if err := json.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("an enum is a name or a number, not %s", b)
	}
	*e = Enum(fmt.Sprintf("UNKNOWN_%d", n))
	return nil
}

// EventMeta is what every stored event carries.
type EventMeta struct {
	// Seq is the event's position in the session's stored log, from 1. It
	// is session wide, so it orders every agent's events together; pass
	// the last one you handled to AfterSeq to resume after it.
	Seq int64
	// ReceivedAt is when the server received the event.
	ReceivedAt time.Time
}

// AgentMeta is what every agent event carries: the stored event's fields
// and the agent's.
type AgentMeta struct {
	EventMeta
	// AgentID is the harness's id for the agent, such as "main".
	AgentID string
	// ParentAgentID is the agent's parent, empty for a root agent. The
	// stored event does not carry it: Watch learns it from the agent's
	// AgentStarted, reading the earlier events first when it resumes, so
	// it is also empty for an agent whose AgentStarted was never stored.
	ParentAgentID string
	// AgentSeq is the event's position in its agent's own sequence, from
	// 1. A harness restart (a resumed session) starts it again.
	AgentSeq uint64
	// At is when the harness emitted the event, by its own clock.
	At time.Time
}

func (m *AgentMeta) setAgentMeta(v AgentMeta) { *m = v }
func (m *EventMeta) setEventMeta(v EventMeta) { *m = v }

// AgentStarted announces an agent. Model and Provider are what the harness
// routed for it, since a sub-agent can run on another model.
type AgentStarted struct {
	AgentMeta        `json:"-"`
	ParentToolCallID string `json:"parent_tool_call_id"`
	Name             string `json:"name"`
	Model            string `json:"model"`
	Provider         string `json:"provider"`
	// Background is true for a sub-agent its parent did not wait for.
	Background bool `json:"background"`
	// SessionID is the SDK's own session id for the agent.
	SessionID string `json:"session_id"`
}

// StateChanged is the agent's state changing: STARTING, WORKING, IDLE,
// AWAITING_PERMISSION, STOPPED, FAILED or LOST. Activity (ACTIVITY_MODEL_CALL,
// ACTIVITY_TOOL, ACTIVITY_RETRYING, ACTIVITY_COMPACTING) is set only while
// WORKING.
type StateChanged struct {
	AgentMeta `json:"-"`
	State     Enum   `json:"state"`
	Reason    string `json:"reason"`
	Activity  Enum   `json:"activity"`
}

// ToolStarted is a tool call starting.
type ToolStarted struct {
	AgentMeta  `json:"-"`
	ToolCallID string `json:"tool_call_id"`
	Name       string `json:"name"`
	// InputSummary is the call's input, shortened by the harness.
	InputSummary string `json:"input_summary"`
	// InputJSON is the call's input as JSON with secrets redacted, cut by
	// the harness at 16 KiB. InputTruncated is true when it was cut (and so
	// is no longer valid JSON). Empty from a harness that does not send it.
	InputJSON      string `json:"input_json"`
	InputTruncated bool   `json:"input_truncated"`
}

// ToolFinished is a tool call ending: Status is SUCCEEDED, ERRORED or
// DENIED.
type ToolFinished struct {
	AgentMeta  `json:"-"`
	ToolCallID string `json:"tool_call_id"`
	Status     Enum   `json:"status"`
	Error      string `json:"error"`
	// Output is the tool's result as text with secrets redacted, cut by the
	// harness at 16 KiB; OutputTruncated is true when it was cut.
	Output          string `json:"output"`
	OutputTruncated bool   `json:"output_truncated"`
}

// TurnStarted is a turn starting. PromptID is the message's
// (SendMessageResponse.PromptID) when the turn answers one.
type TurnStarted struct {
	AgentMeta `json:"-"`
	TurnID    string `json:"turn_id"`
	PromptID  string `json:"prompt_id"`
}

// TurnCompleted is a turn ending. It is the stored event, settled by the
// server against the message's output schema, so it agrees with the
// message GetSession and WaitForReply answer.
type TurnCompleted struct {
	AgentMeta `json:"-"`
	TurnID    string `json:"turn_id"`
	PromptID  string `json:"prompt_id"`
	Success   bool   `json:"success"`
	// Error is the reason a failed turn failed.
	Error string `json:"error"`
	// Failure is FailureStructuredOutputRetries or
	// FailureStructuredOutputInvalid when a structured turn failed over its
	// output, FailureUnattendedTool when an unattended session's turn
	// attempted a tool or asked for a decision, FailureStopped or
	// FailureInterrupted when a stop cut the turn off (IMM-2209),
	// FailureTurnInterrupted when a send now cut it (IMM-2026),
	// FailureCancelled when a person cancelled it (IMM-2452), else empty.
	Failure string `json:"failure"`
	// StructuredOutput is a structured turn's value as JSON (it may be
	// null); nil for an unstructured or failed turn. DecodeTurnStructured
	// decodes it.
	StructuredOutput json.RawMessage `json:"structured_output"`
	// Cancellation is who cancelled the turn and when, on a turn whose
	// Failure is FailureCancelled (IMM-2452); nil otherwise.
	Cancellation *TurnCancellation `json:"cancellation"`
}

// TurnCancellation is who cancelled a turn and when (IMM-2452).
type TurnCancellation struct {
	// By is the person's OIDC subject, or token:<name> for a project token.
	By string `json:"by"`
	// At is when the server accepted the cancel.
	At time.Time `json:"at"`
}

// Message is assistant text output.
type Message struct {
	AgentMeta `json:"-"`
	Text      string `json:"text"`
}

// Thought is the model's reasoning text, apart from its answer.
type Thought struct {
	AgentMeta `json:"-"`
	Text      string `json:"text"`
}

// PromptConsumed says the agent took the prompt PromptID in: at the start
// of its own turn, or folded into a turn already running (IMM-2209). It
// comes once per prompt, before the TurnCompleted that names it.
type PromptConsumed struct {
	AgentMeta `json:"-"`
	PromptID  string `json:"prompt_id"`
}

// AgentFinished is terminal for its agent: State is STOPPED or FAILED.
type AgentFinished struct {
	AgentMeta `json:"-"`
	State     Enum   `json:"state"`
	Error     string `json:"error"`
}

// ProviderError is one failed call to the model provider. It is never
// terminal: the SDK retries, or the turn ends with its own TurnCompleted.
type ProviderError struct {
	AgentMeta `json:"-"`
	// StatusCode is the HTTP status, 0 when there was no answer at all.
	StatusCode int32 `json:"status_code"`
	// Kind classifies the error, such as "rate_limit" or "unknown".
	Kind         string `json:"kind"`
	Message      string `json:"message"`
	Retrying     bool   `json:"retrying"`
	Attempt      uint32 `json:"attempt"`
	MaxRetries   uint32 `json:"max_retries"`
	RetryDelayMS uint32 `json:"retry_delay_ms"`
}

// Hook is one SDK lifecycle hook, passed through for observation.
type Hook struct {
	AgentMeta `json:"-"`
	// Name is the SDK's hook name, such as "PreToolUse" or "Stop".
	Name string `json:"name"`
	// PayloadJSON is the SDK's JSON for the hook, redacted, cut at 64 KiB
	// (Truncated).
	PayloadJSON string `json:"payload_json"`
	Truncated   bool   `json:"truncated"`
	// Category is HOOK_CATEGORY_SESSION, HOOK_CATEGORY_TURN and so on;
	// Source is HOOK_SOURCE_HOOK, HOOK_SOURCE_STREAM, HOOK_SOURCE_SPAN or
	// HOOK_SOURCE_HOST_CALLBACK.
	Category   Enum   `json:"category"`
	Source     Enum   `json:"source"`
	TurnID     string `json:"turn_id"`
	ToolCallID string `json:"tool_call_id"`
	ToolName   string `json:"tool_name"`
	// SDKAgentID is the SDK's own id for the agent; AgentID stays the
	// harness's.
	SDKAgentID string `json:"sdk_agent_id"`
	Error      string `json:"error"`
}

// Compaction is the agent's context being compacted: Phase is
// COMPACTION_PHASE_STARTED or COMPACTION_PHASE_FINISHED, Trigger
// COMPACTION_TRIGGER_AUTO or COMPACTION_TRIGGER_MANUAL.
//
// RequestID is set on the events that answer a Compact call (IMM-2455):
// that call's CompactResponse.RequestID. Exactly one FINISHED carries it,
// and Error is set on it when the compaction failed or the harness refused
// it, in which case the context is as it was.
type Compaction struct {
	AgentMeta `json:"-"`
	Phase     Enum   `json:"phase"`
	Trigger   Enum   `json:"trigger"`
	RequestID string `json:"request_id"`
	Error     string `json:"error"`
}

// ContextUsage is a reading of how full the agent's context is (IMM-2455),
// sent after each turn of the root agent and after each compaction by a
// harness that says Capabilities.ContextUsageEvents. WindowTokens is the
// window UsedTokens is measured against (0 when the harness did not say);
// Estimated is set when UsedTokens is an estimate, which it always is for
// the Claude harness. The newest reading is also Session.Context.
type ContextUsage struct {
	AgentMeta    `json:"-"`
	UsedTokens   int64  `json:"used_tokens,string"`
	WindowTokens int64  `json:"window_tokens,string"`
	Estimated    bool   `json:"estimated"`
	Model        string `json:"model"`
}

// AgentModelChanged sets the agent's model after AgentStarted went out
// (IMM-2624): a sub-agent's real model is known from its first assistant
// message. Model is never empty.
type AgentModelChanged struct {
	AgentMeta `json:"-"`
	Model     string `json:"model"`
}

// BackgroundTask is one live background task (IMM-2926). Kind is a
// BACKGROUND_TASK_KIND_ name: SHELL, MONITOR, AGENT, WORKFLOW or OTHER.
type BackgroundTask struct {
	TaskID      string    `json:"task_id"`
	Kind        Enum      `json:"kind"`
	Description string    `json:"description"`
	StartedAt   time.Time `json:"started_at"`
}

// BackgroundTasksChanged replaces the agent's live background tasks with
// Tasks (IMM-2926): the whole list every time, empty when none is left.
type BackgroundTasksChanged struct {
	AgentMeta `json:"-"`
	Tasks     []BackgroundTask `json:"tasks"`
}

// WorkspaceChanged is the agent's working directory or worktree changing.
type WorkspaceChanged struct {
	AgentMeta       `json:"-"`
	Cwd             string `json:"cwd"`
	WorktreePath    string `json:"worktree_path"`
	WorktreeRemoved bool   `json:"worktree_removed"`
}

// TaskUpdated is a task of the agent's task list created or changing
// status: TASK_STATUS_PENDING, TASK_STATUS_IN_PROGRESS or
// TASK_STATUS_COMPLETED.
type TaskUpdated struct {
	AgentMeta `json:"-"`
	TaskID    string `json:"task_id"`
	Subject   string `json:"subject"`
	Status    Enum   `json:"status"`
}

// Progress is a running summary of what the agent is doing.
type Progress struct {
	AgentMeta `json:"-"`
	Summary   string `json:"summary"`
	LastTool  string `json:"last_tool"`
}

// Usage reports token counts and cost for a turn.
type Usage struct {
	AgentMeta        `json:"-"`
	InputTokens      int64   `json:"input_tokens,string"`
	OutputTokens     int64   `json:"output_tokens,string"`
	CacheReadTokens  int64   `json:"cache_read_tokens,string"`
	CacheWriteTokens int64   `json:"cache_write_tokens,string"`
	CostUSD          float64 `json:"cost_usd"`
	Model            string  `json:"model"`
	TurnID           string  `json:"turn_id"`
}

// PermissionSuggestion is a rule a person may apply with their answer.
type PermissionSuggestion struct {
	Allow        bool   `json:"allow"`
	Rule         string `json:"rule"`
	SuggestionID string `json:"suggestion_id"`
	// ToolName and RuleContent are the rule in structured form (IMM-2417),
	// empty when the harness gave none; RuleContent is empty for a rule on
	// the whole tool.
	ToolName    string `json:"tool_name"`
	RuleContent string `json:"rule_content"`
}

// PermissionRequested is a tool call held for a person's decision. In a
// Snapshot's PendingPermissions its AgentMeta is zero.
type PermissionRequested struct {
	AgentMeta  `json:"-"`
	RequestID  string `json:"request_id"`
	ToolCallID string `json:"tool_call_id"`
	ToolName   string `json:"tool_name"`
	// InputJSON is the call's input as JSON, cut when InputTruncated.
	InputJSON      string                 `json:"input_json"`
	Suggestions    []PermissionSuggestion `json:"suggestions"`
	InputTruncated bool                   `json:"input_truncated"`
	// TargetRealPath and CwdRealPath are set only for a file-edit call whose
	// target the harness resolved (IMM-2579): the real path it would write and
	// the real path of the agent's working directory, symlinks followed.
	TargetRealPath string `json:"target_real_path"`
	CwdRealPath    string `json:"cwd_real_path"`
	// TargetRootRealPath is the real path of the target's /repos/<name>
	// folder, set when the target is under /repos (IMM-3055).
	TargetRootRealPath string `json:"target_root_real_path"`
}

// PermissionResolved closes a PermissionRequested: Outcome is
// PERMISSION_OUTCOME_ALLOWED, PERMISSION_OUTCOME_DENIED or
// PERMISSION_OUTCOME_CANCELLED, and AnsweredBy (PERMISSION_ANSWERER_PERSON,
// _RULE, _TIMEOUT, _AUTO or _AUTO_EDITS) and Answerer are unset when cancelled. A call a
// project's always-allow rule allowed is answered by _RULE, with the rule in Rule.
type PermissionResolved struct {
	AgentMeta  `json:"-"`
	RequestID  string `json:"request_id"`
	Outcome    Enum   `json:"outcome"`
	AnsweredBy Enum   `json:"answered_by"`
	Answerer   string `json:"answerer"`
	// Rule is the project rule that allowed the call, such as
	// "Bash(npm test:*)", when AnsweredBy is PERMISSION_ANSWERER_RULE
	// (IMM-2417).
	Rule string `json:"rule"`
	// RuleTier is the tier Rule came from: "project", "organization" or
	// "install" (IMM-2907). Empty from a harness older than IMM-2907.
	RuleTier string `json:"rule_tier"`
}

// QuestionOption is one choice of a Question.
type QuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

// Question is one question of a QuestionAsked.
type Question struct {
	Question    string           `json:"question"`
	Header      string           `json:"header"`
	MultiSelect bool             `json:"multi_select"`
	Options     []QuestionOption `json:"options"`
}

// QuestionAsked is a question the agent holds for a person's answer. In a
// Snapshot's PendingQuestions its AgentMeta is zero.
type QuestionAsked struct {
	AgentMeta  `json:"-"`
	RequestID  string     `json:"request_id"`
	ToolCallID string     `json:"tool_call_id"`
	Questions  []Question `json:"questions"`
}

// QuestionResponse is how one Question was answered.
type QuestionResponse struct {
	Question string   `json:"question"`
	Selected []string `json:"selected"`
	Custom   string   `json:"custom"`
	Discuss  bool     `json:"discuss"`
	// Answer is the text the model was given.
	Answer string `json:"answer"`
}

// QuestionAnswered closes a QuestionAsked: Outcome is
// QUESTION_OUTCOME_ANSWERED or QUESTION_OUTCOME_CANCELLED.
type QuestionAnswered struct {
	AgentMeta  `json:"-"`
	RequestID  string             `json:"request_id"`
	Outcome    Enum               `json:"outcome"`
	Answers    []QuestionResponse `json:"answers"`
	AnsweredBy Enum               `json:"answered_by"`
	Answerer   string             `json:"answerer"`
}

// Capabilities is what a harness says it can report.
type Capabilities struct {
	SubagentTools      bool     `json:"subagent_tools"`
	SubagentState      bool     `json:"subagent_state"`
	ExactParentLinks   bool     `json:"exact_parent_links"`
	PermissionRequests bool     `json:"permission_requests"`
	AgentModel         bool     `json:"agent_model"`
	AgentProvider      bool     `json:"agent_provider"`
	HookNames          []string `json:"hook_names"`
	ModelCallActivity  bool     `json:"model_call_activity"`
	AllowedTools       []string `json:"allowed_tools"`
	CompactionEvents   bool     `json:"compaction_events"`
	CwdEvents          bool     `json:"cwd_events"`
	WorktreeEvents     bool     `json:"worktree_events"`
	TaskEvents         bool     `json:"task_events"`
	ProgressEvents     bool     `json:"progress_events"`
	UsageEvents        bool     `json:"usage_events"`
	UsagePerAgent      bool     `json:"usage_per_agent"`
	ThoughtEvents      bool     `json:"thought_events"`
	QuestionRequests   bool     `json:"question_requests"`
	StructuredOutput   bool     `json:"structured_output"`
	// Unattended is set when the harness runs this session with no tools
	// and nobody to ask (IMM-2217).
	Unattended     bool `json:"unattended"`
	PromptConsumed bool `json:"prompt_consumed"`
	// FreshTurns is set when the harness runs a fresh message's turn with
	// none of the session's earlier turns (IMM-2221); the server sends a
	// fresh message only to a harness that says so.
	FreshTurns bool `json:"fresh_turns"`
	// Temperature is set when the harness honours a message's temperature
	// (IMM-2219).
	Temperature bool `json:"temperature"`
	// InterruptTurn is set when the harness honours an InterruptTurn, cutting
	// the running turn short and staying up (IMM-2026).
	InterruptTurn bool `json:"interrupt_turn"`
	// ProjectPermissionRules is set when the harness takes the project's
	// always-allow rules and runs a call that matches one without asking
	// (IMM-2417).
	ProjectPermissionRules bool `json:"project_permission_rules"`
	// InlineMediaTypes are the attachment media types the harness gives
	// its model as content blocks, and AttachmentFiles says it writes any
	// other attachment as a file into the working directory (IMM-2220).
	InlineMediaTypes []string `json:"inline_media_types"`
	AttachmentFiles  bool     `json:"attachment_files"`
	// CompactContext is set when the harness compacts the context on request
	// (Client.Compact, IMM-2455); ContextUsageEvents when it sends
	// ContextUsage readings.
	CompactContext     bool `json:"compact_context"`
	ContextUsageEvents bool `json:"context_usage_events"`
	// LiveMcpServers is set when the harness changes the running query's
	// MCP servers on a McpServers push (IMM-2773).
	LiveMcpServers bool `json:"live_mcp_servers"`
	// LiveSessionContext is set when the harness rewrites its session.md on
	// a SessionContext push (IMM-2776).
	LiveSessionContext bool `json:"live_session_context"`
	// RepoClones is set when the harness clones the repositories in
	// HUDDLE_REPO_CLONES (IMM-3052).
	RepoClones bool `json:"repo_clones"`
	// SessionGoal is set when the harness holds the agent to the session's
	// goal (IMM-3058).
	SessionGoal bool `json:"session_goal"`
	// DispatchBackgroundDefault is set when the harness leaves an omitted
	// dispatch_agent background unset and the server decides (IMM-3103).
	DispatchBackgroundDefault bool `json:"dispatch_background_default"`
}

// Hello is the harness identifying itself; it comes first, and again
// after a resumed session relaunches the harness.
type Hello struct {
	EventMeta      `json:"-"`
	HarnessID      string       `json:"harness_id"`
	HarnessKind    string       `json:"harness_kind"`
	HarnessVersion string       `json:"harness_version"`
	Capabilities   Capabilities `json:"capabilities"`
}

// Heartbeat keeps the harness's stream alive.
type Heartbeat struct {
	EventMeta `json:"-"`
	SentAt    time.Time `json:"sent_at"`
}

// RepoCloneReport is the harness's report of one linked repository: cloning
// (it started), then cloned into the session, updated, or failed. The
// server stores it as a "repo_clone" event, which Watch delivers to Handlers.RepoCloneReport.
type RepoCloneReport struct {
	EventMeta `json:"-"`
	// Repository is the linked repository's "owner/name".
	Repository string `json:"repository"`
	// Path is where it lives in the session, /repos/<folder>.
	Path string `json:"path"`
	// Status is "cloning" (progress, replaced by the final report of the
	// same Repository and Path), "cloned", "updated" or "failed".
	Status string `json:"status"`
	// Reason says why a clone failed, or that a "cloned" one retried an
	// interrupted clone; empty otherwise. It never carries a token or a URL
	// with credentials.
	Reason string `json:"reason"`
}

// SnapshotTool is a tool call an agent had in flight at snapshot time.
type SnapshotTool struct {
	ToolCallID string    `json:"tool_call_id"`
	Name       string    `json:"name"`
	Status     Enum      `json:"status"`
	StartedAt  time.Time `json:"started_at"`
}

// SnapshotTask is one task of an agent's task list in a Snapshot.
type SnapshotTask struct {
	TaskID  string `json:"task_id"`
	Subject string `json:"subject"`
	Status  Enum   `json:"status"`
}

// SnapshotAgent is one agent of a Snapshot, finished ones included.
type SnapshotAgent struct {
	AgentID            string                `json:"agent_id"`
	ParentAgentID      string                `json:"parent_agent_id"`
	ParentToolCallID   string                `json:"parent_tool_call_id"`
	Name               string                `json:"name"`
	Model              string                `json:"model"`
	Provider           string                `json:"provider"`
	State              Enum                  `json:"state"`
	ToolsInFlight      []SnapshotTool        `json:"tools_in_flight"`
	LastSeq            uint64                `json:"last_seq,string"`
	UpdatedAt          time.Time             `json:"updated_at"`
	SessionID          string                `json:"session_id"`
	Background         bool                  `json:"background"`
	Activity           Enum                  `json:"activity"`
	Cwd                string                `json:"cwd"`
	WorktreePath       string                `json:"worktree_path"`
	Tasks              []SnapshotTask        `json:"tasks"`
	PendingPermissions []PermissionRequested `json:"pending_permissions"`
	PendingQuestions   []QuestionAsked       `json:"pending_questions"`
	BackgroundTasks    []BackgroundTask      `json:"background_tasks"`
}

// Snapshot is the harness's full view of its agent tree, sent on a
// reconnect or when asked.
type Snapshot struct {
	EventMeta `json:"-"`
	RequestID string          `json:"request_id"`
	TakenAt   time.Time       `json:"taken_at"`
	Agents    []SnapshotAgent `json:"agents"`
}

// UnmarshalJSON reads the stored turn_completed, its failure enum (a name,
// or a number for a value newer than the client) mapped to the client's
// Failure constants: an unknown one is "".
func (e *TurnCompleted) UnmarshalJSON(b []byte) error {
	if isNull(b) {
		return nil
	}
	type plain TurnCompleted
	var w struct {
		plain
		Failure Enum `json:"failure"`
	}
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	*e = TurnCompleted(w.plain)
	e.Failure = turnFailures[string(w.Failure)]
	return nil
}

// turnFailures maps the stored TurnCompleted.failure enum to the client's
// Failure constants.
var turnFailures = map[string]string{
	"TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES": FailureStructuredOutputRetries,
	"TURN_FAILURE_STRUCTURED_OUTPUT_INVALID": FailureStructuredOutputInvalid,
	"TURN_FAILURE_UNATTENDED_TOOL":           FailureUnattendedTool,
	"TURN_FAILURE_STOPPED":                   FailureStopped,
	"TURN_FAILURE_INTERRUPTED":               FailureInterrupted,
	// IMM-2026: a turn cut short on request, the harness still running.
	"TURN_FAILURE_TURN_INTERRUPTED": FailureTurnInterrupted,
	// IMM-2452: a turn a person cancelled.
	"TURN_FAILURE_CANCELLED": FailureCancelled,
}

// DecodeTurnStructured decodes a TurnCompleted's structured value into a T,
// as DecodeStructured does for a message. A value of JSON null decodes as
// null does (T's zero value, for most T). The errors say why there is no
// value: a *TurnFailedError for a failed turn, carrying its reason, or
// ErrNotStructured for a turn that succeeded with no structured value (an
// unstructured message's), and a *StructuredDecodeError holding a value
// that does not decode into a T.
func DecodeTurnStructured[T any](e TurnCompleted) (T, error) {
	var out T
	if !e.Success {
		return out, &TurnFailedError{Failure: e.Failure, Reason: e.Error}
	}
	if len(e.StructuredOutput) == 0 {
		return out, ErrNotStructured
	}
	return decodeStructuredValue[T](e.StructuredOutput)
}

// storedEvent is one event of a ListEvents page, its payload kept as raw
// JSON for decoding.
type storedEvent struct {
	Seq        int64           `json:"seq"`
	ReceivedAt time.Time       `json:"received_at"`
	Kind       string          `json:"kind"`
	Event      json.RawMessage `json:"event"`
}

// public is the event as ListEvents answers it, its payload decoded as
// encoding/json decodes into an any.
func (s storedEvent) public() (Event, error) {
	e := Event{Seq: s.Seq, ReceivedAt: s.ReceivedAt, Kind: s.Kind}
	if len(s.Event) > 0 {
		if err := json.Unmarshal(s.Event, &e.Event); err != nil {
			return e, err
		}
	}
	return e, nil
}

// envelope is a stored event's FromHarness, opened one level: the agent
// event's own fields, and each payload as raw JSON keyed by its proto
// field name, which is the stored event's kind.
type envelope struct {
	agentID  string
	agentSeq uint64
	at       time.Time
	// payload is the kind's message, or nil when the event holds none.
	payload json.RawMessage
	agent   bool
}

func openEnvelope(s storedEvent) (envelope, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(s.Event, &top); err != nil {
		return envelope{}, err
	}
	raw, ok := top["agent_event"]
	if !ok {
		return envelope{payload: top[s.Kind]}, nil
	}
	var ae struct {
		AgentID string    `json:"agent_id"`
		Seq     uint64    `json:"seq,string"`
		At      time.Time `json:"at"`
	}
	if err := json.Unmarshal(raw, &ae); err != nil {
		return envelope{}, err
	}
	var kinds map[string]json.RawMessage
	if err := json.Unmarshal(raw, &kinds); err != nil {
		return envelope{}, err
	}
	return envelope{agentID: ae.AgentID, agentSeq: ae.Seq, at: ae.At, payload: kinds[s.Kind], agent: true}, nil
}

// agentEvent is the constraint of the typed agent events: a pointer to one
// sets its AgentMeta.
type agentEvent[T any] interface {
	*T
	setAgentMeta(AgentMeta)
}

// harnessEvent is the same for Hello, Heartbeat and Snapshot.
type harnessEvent[T any] interface {
	*T
	setEventMeta(EventMeta)
}

// decodeAgent decodes payload into a T with meta, for fn; a nil fn is
// skipped without decoding.
func decodeAgent[T any, P agentEvent[T]](fn func(T) error, payload json.RawMessage, meta AgentMeta, fix func(*T)) error {
	if fn == nil {
		return nil
	}
	var v T
	if err := unmarshalPayload(payload, &v); err != nil {
		return &DecodeError{Seq: meta.Seq, Err: err}
	}
	P(&v).setAgentMeta(meta)
	if fix != nil {
		fix(&v)
	}
	return fn(v)
}

func decodeHarness[T any, P harnessEvent[T]](fn func(T) error, payload json.RawMessage, meta EventMeta) error {
	if fn == nil {
		return nil
	}
	var v T
	if err := unmarshalPayload(payload, &v); err != nil {
		return &DecodeError{Seq: meta.Seq, Err: err}
	}
	P(&v).setEventMeta(meta)
	return fn(v)
}

// unmarshalPayload decodes a payload; an absent one, which protojson
// writes for a message whose fields are all unset, is the zero value.
func unmarshalPayload(payload json.RawMessage, v any) error {
	if len(payload) == 0 {
		return nil
	}
	return json.Unmarshal(payload, v)
}

// DecodeError is Watch's error for an event of a kind with a handler that
// could not be decoded. Seq is the event's: Watch again with AfterSeq(Seq)
// to skip it.
type DecodeError struct {
	Seq  int64
	Kind string
	Err  error
}

func (e *DecodeError) Error() string {
	return fmt.Sprintf("decode the %s event at seq %d: %v", e.Kind, e.Seq, e.Err)
}

func (e *DecodeError) Unwrap() error { return e.Err }
