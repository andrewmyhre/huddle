// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

// Package state is the reference state machine for the common agent-state
// contract that every harness container presents to Huddle, whatever SDK it
// runs. The wire contract is proto/huddle/harness/v1/harness.proto and the
// prose is docs/harness-contract.md; this package models what a consumer of
// one FromHarness stream (Huddle itself) does to keep a correct tree of
// agents and tool calls. It is pure Go with no I/O, and the caller passes the
// time into every method.
//
// The rules, numbered as in the contract:
//
//  1. Ordering per agent. Events for an agent apply in seq order. A seq at
//     or below the last applied seq is a duplicate and is dropped. A seq
//     beyond the next one is buffered, and View.Gap is true until the missing
//     events arrive or a snapshot covers them; buffered events then apply in
//     order. An event that cannot be applied but has a valid (agent, seq)
//     slot still consumes its seq, so a bad or ignorable event never wedges
//     the agent's stream.
//
//  2. Unknown parent. An AgentStarted whose parent is not yet in the tree is
//     held until the parent's AgentStarted arrives or a snapshot provides
//     it, then attached. While held the agent is not shown, its later events
//     wait behind it, and View.Gap is true.
//
//  3. Tools. ToolStarted adds a RUNNING tool to the agent's in-flight list
//     and ToolFinished removes it. ToolFinished for an unknown tool call id
//     is ignored (its seq is still consumed).
//
//  4. States are independent per agent. No event of one agent changes the
//     state of another; a parent finishing leaves its children alone.
//
//  5. Working means WORKING. An agent with tools in flight reads WORKING;
//     otherwise it reads the last state an event set (STARTING after
//     AgentStarted, then StateChanged or AgentFinished). TurnStarted,
//     TurnCompleted and Message record facts and never set state, so IDLE is
//     never inferred. One exception: a stated AWAITING_PERMISSION is kept
//     while tools are in flight, because a permission prompt is always about
//     a tool in flight and is the one state a person must act on. While an
//     agent reads WORKING, View also reports Activity: TOOL while a tool is
//     in flight, else the last StateChanged.activity, else UNSPECIFIED; a
//     StateChanged to a non-WORKING state clears it. AgentStarted may also
//     carry a session_id (opaque to Huddle) and a background flag, both
//     shown as-is.
//
//  6. Liveness. Every message received refreshes liveness, whether or not it
//     was valid. If nothing arrived for longer than the liveness timeout,
//     View reports Lost and shows every non-terminal agent as LOST, with its
//     in-flight tools marked Lost and no permission request or question
//     listed or answerable. Stored state is never overwritten, so the next message
//     restores the real view; STOPPED and FAILED stay as they are.
//
//  7. Snapshot merge. Each snapshot node replaces the agent when the node's
//     last_seq is at least the agent's applied seq; otherwise the newer
//     applied state stays. An agent absent from the snapshot is dropped,
//     unless its latest applied event is stamped after the snapshot's
//     taken_at (the snapshot cannot cover an event that happened after it
//     was taken). A snapshot with no taken_at covers everything. Buffered
//     events the snapshot covers are discarded and the rest then apply in
//     order.
//
//  8. Capabilities. Hello sets them and View exposes them, so a UI can say
//     "not reported by this harness" instead of showing an empty list as
//     fact. Before any Hello they are all false.
//
//  9. Compaction, workspace and tasks. Compaction STARTED sets the agent
//     WORKING with activity COMPACTING, like a StateChanged would, because a
//     compaction can run outside a turn (a manual /compact produces no
//     assistant output); Compaction FINISHED ends that activity and leaves
//     the state alone. WorkspaceChanged sets the agent's cwd and worktree
//     path from its non-empty fields; worktree_removed clears the worktree
//     path when it names the current one. TaskUpdated adds the task to the
//     agent's task list, in creation order, or updates its status (and its
//     subject, when one is given). These are facts: AgentFinished keeps
//     them, and a snapshot node replaces them.
//
// Questions (IMM-2015) follow the permission requests exactly: QuestionAsked
// adds a held question to its agent, QuestionAnswered closes it, AgentFinished
// drops what is left, a snapshot node's pending_questions are authoritative,
// a LOST agent lists none, and AnswerQuestion records the hub's answer so a
// second answer is refused until the harness confirms or a resync says the
// harness never got it. The agent's state stays the harness's to set; the
// Claude harness reads AWAITING_PERMISSION while it holds a question.
//
// A Hook event is a raw SDK lifecycle hook passed through for observation.
// It consumes its seq like any other event, so ordering holds around it, but
// it never changes state, tools or anything else in the tree: the tree is
// state, not a log.
//
// A Tree is not safe for concurrent use; callers lock.
package state

import (
	"errors"
	"sort"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// FinishedAgentTTL is how long a STOPPED or FAILED sub-agent stays in the
// tree after it finished (IMM-2584), on the hub's clock. The Claude harness
// drops its own copy after the same window (FINISHED_AGENT_TTL_MS in
// harnesses/claude/src/mapper.ts); keep them equal.
const FinishedAgentTTL = 10 * time.Minute

// DefaultLivenessTimeout is used when Options.LivenessTimeout is zero.
const DefaultLivenessTimeout = 10 * time.Second

var (
	// ErrMalformed is returned by Apply for an event that has no (agent,
	// seq) slot: nil, an empty agent_id or seq 0. Nothing is recorded
	// except liveness.
	ErrMalformed = errors.New("state: malformed event: needs agent_id and seq >= 1")
	// ErrInvalidEvent is returned by Apply for an event with a valid slot
	// but invalid content: no kind, a state a harness may not send, a
	// non-terminal status in ToolFinished, an empty tool_call_id in
	// ToolStarted, an empty name in Hook, a Compaction phase that is neither
	// STARTED nor FINISHED, a WorkspaceChanged with neither cwd nor
	// worktree_path (or worktree_removed with no worktree_path), a
	// TaskUpdated with no task_id or no status, an AgentStarted that is not
	// seq 1, or a seq 1 that is not AgentStarted. The event still consumes its seq, as a no-op, so the
	// agent's stream does not wedge.
	ErrInvalidEvent = errors.New("state: invalid event content; consumed as a no-op")
	// ErrInvalidSnapshot is returned by ApplySnapshot for a nil snapshot, a
	// node with an empty agent_id, a duplicate node or a node in LOST or
	// AGENT_STATE_UNSPECIFIED. The snapshot is not applied at all.
	ErrInvalidSnapshot = errors.New("state: invalid snapshot; not applied")
)

// Options configures a Tree.
type Options struct {
	// LivenessTimeout is how long the harness may be silent before View
	// reports it as lost. Zero or negative means DefaultLivenessTimeout.
	LivenessTimeout time.Duration
}

// Capabilities is what the harness said it reports, from Hello. A false
// field means the harness does not report that thing, not that nothing of
// the kind exists.
type Capabilities struct {
	SubagentTools      bool
	SubagentState      bool
	ExactParentLinks   bool
	PermissionRequests bool
	// QuestionRequests is true when the harness holds the agent's questions
	// for a person's answer (QuestionAsked, IMM-2015).
	QuestionRequests bool
	// ProjectPermissionRules is true when the harness takes the project's
	// always-allow rules (PermissionRules, IMM-2417) and runs a call that
	// matches one without asking.
	ProjectPermissionRules bool
	// LiveMcpServers is true when the harness takes McpServers (IMM-2773)
	// and changes the running query's MCP servers to match.
	LiveMcpServers bool
	// LiveSessionContext is true when the harness takes SessionContext
	// (IMM-2776) and rewrites its session.md to match.
	LiveSessionContext bool
	// RepoClones is true when the harness clones the repositories in
	// HUDDLE_REPO_CLONES (IMM-3052).
	RepoClones bool
	// SessionGoal is true when the harness holds the agent to the session's
	// goal (SessionGoal, IMM-3058) and reports a GoalOutcome.
	SessionGoal   bool
	AgentModel    bool
	AgentProvider bool
	// ModelCallActivity is true when the harness reports ACTIVITY_MODEL_CALL
	// in StateChanged.activity from a real SDK signal, not by inference; see
	// docs/harness-contract.md.
	ModelCallActivity bool
	// CompactionEvents, CwdEvents, WorktreeEvents and TaskEvents are true
	// when the harness sends Compaction, WorkspaceChanged.cwd,
	// WorkspaceChanged.worktree_path and TaskUpdated; false means an empty
	// cwd, worktree or task list is "not reported", not "none".
	CompactionEvents bool
	CwdEvents        bool
	WorktreeEvents   bool
	TaskEvents       bool
	// ProgressEvents is true when the harness sends Progress, a running
	// summary of what the agent is doing and the last tool it ran. Observation
	// only: it never sets state, like Hook.
	ProgressEvents bool
	// HookNames are the SDK lifecycle hooks the harness forwards as Hook
	// events, by the SDK's own names. Empty before Hello.
	HookNames []string
	// AllowedTools are the tool names the harness lets run; every other tool
	// call is denied. Empty before Hello or when the harness does not report
	// an allowlist.
	AllowedTools []string
	// StructuredOutput is true when the harness honours a prompt's
	// output_schema and reports TurnCompleted.structured_output (IMM-2191).
	StructuredOutput bool
}

type toolCall struct {
	id           string
	name         string
	inputSummary string
}

type task struct {
	id      string
	subject string
	status  harnessv1.TaskStatus
}

// PermissionRequest is a tool call an agent holds for a human decision
// (PermissionRequested, IMM-2063). The harness gates the call and waits for a
// PermissionDecision; the view lists it until the harness's
// PermissionResolved closes it. An agent may hold several at once.
type PermissionRequest struct {
	RequestID  string
	ToolCallID string
	ToolName   string
	// InputJSON is the proposed tool input as JSON, whole unless
	// InputTruncated says the harness cut it.
	InputJSON      string
	InputTruncated bool
	// TargetRealPath and CwdRealPath are the harness's own resolution of a
	// file-edit call's target and of the agent's working directory, symlinks
	// followed; empty when not resolved (IMM-2579).
	TargetRealPath string
	CwdRealPath    string
	// TargetRootRealPath is the real path of the target's /repos/<name>
	// folder when the target is under /repos (IMM-3055); empty otherwise.
	TargetRootRealPath string
	Suggestions        []PermissionSuggestion
	// RequestedAt is the harness's time for the request: its event's at,
	// or the hub's time when the hub first saw it in a snapshot.
	RequestedAt time.Time
	// ListedAt is when the hub first listed the request, on the hub's own
	// clock, whatever the harness stamped; a resync keeps it. It is what a
	// held-call deadline counts from (IMM-2012), so neither a harness's
	// clock nor an event with no at can move or remove the deadline.
	ListedAt time.Time
	// Answer is the decision the hub sent for it, nil while nobody has
	// answered. A request with an Answer is still listed until the harness
	// confirms it, and cannot be answered again.
	Answer *PermissionAnswer
}

// PermissionSuggestion is one standing rule a request offers to add with an
// allow: its id (what a decision names to apply it), its behavior (run or
// deny matching calls) and its human-readable form.
type PermissionSuggestion struct {
	ID    string
	Allow bool
	Rule  string
	// ToolName and RuleContent are the rule in structured form (IMM-2417),
	// empty when the harness gave none; RuleContent is empty for a
	// whole-tool rule.
	ToolName    string
	RuleContent string
}

// PermissionAnswer is the hub's audit of a decision: what decided it (a
// person, a rule or a timeout), the person's subject when it was a person,
// the decision and when it was sent.
type PermissionAnswer struct {
	AnsweredBy harnessv1.PermissionAnswerer
	Answerer   string
	Allow      bool
	At         time.Time
}

// QuestionRequest is a question an agent holds for a person's answer
// (QuestionAsked, IMM-2015). The view lists it until the harness's
// QuestionAnswered closes it. An agent may hold several at once.
type QuestionRequest struct {
	RequestID   string
	ToolCallID  string
	Questions   []Question
	RequestedAt time.Time
	// ListedAt is when the hub first listed the question, on the hub's own
	// clock, as PermissionRequest.ListedAt; a resync keeps it. The held-call
	// deadline (IMM-2177) counts from it.
	ListedAt time.Time
	// Answer is the hub's record of the answer it sent, nil while nobody has
	// answered. A question with an Answer is still listed until the harness
	// confirms it, and cannot be answered again.
	Answer *QuestionAnswerAudit
}

// Question is one question of a QuestionRequest.
type Question struct {
	Text        string
	Header      string
	MultiSelect bool
	Options     []QuestionOption
}

// QuestionOption is one choice of a Question.
type QuestionOption struct {
	Label       string
	Description string
}

// QuestionAnswerAudit is the hub's record of an answer: what answered it (a
// person, or a timeout), the person's subject, and when it was sent.
type QuestionAnswerAudit struct {
	AnsweredBy harnessv1.PermissionAnswerer
	Answerer   string
	At         time.Time
}

// PermissionResolution is how the agent's last held call ended: the
// harness's outcome, the answer that decided it (nil when it was cancelled
// before any answer), and when the harness closed it. The harness's
// PermissionResolved is authoritative (IMM-2011): Outcome is what happened,
// Answer.Allow follows it, and Answer names the decision the harness says
// it applied (PermissionResolved.answered_by and answerer), not whichever
// answer the hub happened to record last.
type PermissionResolution struct {
	RequestID  string
	ToolCallID string
	ToolName   string
	Outcome    harnessv1.PermissionOutcome
	Answer     *PermissionAnswer
	ResolvedAt time.Time
}

type agent struct {
	id           string
	parentID     string
	parentToolID string
	name         string
	model        string
	provider     string
	// backgroundTasks is the latest BackgroundTasksChanged list (IMM-2926).
	backgroundTasks []BackgroundTask
	// state is the last state an event or snapshot set; View derives the
	// displayed state from it (rule 5). stateAt is when the tree first held
	// it, on the hub's clock (IMM-2153); setState moves it only when the
	// state changes.
	state   harnessv1.AgentState
	stateAt time.Time
	// activity is the last WORKING StateChanged.activity (or snapshot node
	// activity); a non-WORKING StateChanged clears it. View reports it only
	// while the shown state is WORKING and no tool is in flight.
	activity harnessv1.Activity
	err      string
	tools    []*toolCall
	// sessionID and background carry AgentStarted (or a snapshot node):
	// session_id is opaque to Huddle, background is the harness's own
	// concept.
	sessionID  string
	background bool
	// startAt is AgentStarted.at, zero for an agent first seen in a
	// snapshot; order is the attach order, the tie break.
	startAt time.Time
	order   uint64
	// lastAt is when the latest applied event happened, for rule 7.
	lastAt    time.Time
	updatedAt time.Time

	turnOpen     bool
	turnID       string
	turnPromptID string
	// outerTurnID and outerPromptID are the turn that was open when another
	// started inside it (IMM-2205): the Claude harness fails a prompt in a
	// turn of its own while a turn the CLI runs on its own stays open, so
	// that inner turn's completion reopens the outer one rather than
	// reporting no turn open. Empty when no turn is nested.
	outerTurnID     string
	outerPromptID   string
	lastTurnSuccess bool
	lastTurnError   string
	lastMessage     string
	// providerError is the latest ProviderError's message since the agent
	// last produced output (a Message or a ToolStarted) or started a turn;
	// empty when the provider is answering.
	providerError string

	// cwd and worktree are as WorkspaceChanged (or a snapshot node) last set
	// them; tasks is the task list in creation order (rule 9).
	cwd      string
	worktree string
	tasks    []*task
	// permissions are the calls held for a human decision
	// (PermissionRequested, IMM-2063) that the harness has not closed yet, in
	// request order. lastPermission is how the latest closed one ended, the
	// audit of who answered it included.
	permissions    []*PermissionRequest
	lastPermission *PermissionResolution
	// questions are the questions held for a person's answer (QuestionAsked,
	// IMM-2015) that the harness has not closed yet, in request order.
	questions []*QuestionRequest
}

// setState sets the agent's state, moving stateAt to now only when the
// state changes, so a repeated StateChanged does not restart its clock.
func (a *agent) setState(s harnessv1.AgentState, now time.Time) {
	if a.state != s {
		a.stateAt = now
	}
	a.state = s
}

// question is the agent's held question with this id, or nil.
func (a *agent) question(requestID string) *QuestionRequest {
	for _, q := range a.questions {
		if q.RequestID == requestID {
			return q
		}
	}
	return nil
}

// permission is the agent's held request with this id, or nil.
func (a *agent) permission(requestID string) *PermissionRequest {
	for _, p := range a.permissions {
		if p.RequestID == requestID {
			return p
		}
	}
	return nil
}

func (a *agent) terminal() bool {
	return a.state == harnessv1.AgentState_STOPPED || a.state == harnessv1.AgentState_FAILED
}

func (a *agent) task(id string) *task {
	for _, tk := range a.tasks {
		if tk.id == id {
			return tk
		}
	}
	return nil
}

func (a *agent) toolIndex(id string) int {
	for i, tc := range a.tools {
		if tc.id == id {
			return i
		}
	}
	return -1
}

// pending is one buffered event; invalid events are consumed as no-ops.
type pending struct {
	ev      *harnessv1.AgentEvent
	invalid bool
}

// stream is the seq position of one agent id, whether or not the agent is
// attached yet.
type stream struct {
	applied uint64
	pending map[uint64]pending
}

// Tree is the reference state machine for one Attach stream.
type Tree struct {
	timeout     time.Duration
	helloed     bool
	harnessID   string
	harnessKind string
	harnessVer  string
	caps        Capabilities
	lastContact time.Time
	contacted   bool
	agents      map[string]*agent
	streams     map[string]*stream
	nextOrder   uint64
	// retired are the agents a person dismissed (Retire, IMM-2625): a
	// snapshot that still lists one does not bring it back.
	retired map[string]bool
}

// New returns an empty Tree.
func New(opts Options) *Tree {
	timeout := opts.LivenessTimeout
	if timeout <= 0 {
		timeout = DefaultLivenessTimeout
	}
	return &Tree{
		timeout: timeout,
		agents:  make(map[string]*agent),
		streams: make(map[string]*stream),
	}
}

// asTime converts a wire timestamp, mapping an absent one to the zero time
// (timestamppb maps nil to the Unix epoch).
func asTime(ts *timestamppb.Timestamp) time.Time {
	if ts == nil {
		return time.Time{}
	}
	return ts.AsTime()
}

// touch records that a message arrived (rule 6).
func (t *Tree) touch(now time.Time) {
	t.lastContact = now
	t.contacted = true
}

// Hello records the harness identity and capabilities (rule 8). A later
// Hello, as on a reconnect, replaces them. A nil Hello still counts for
// liveness and leaves the capabilities all false.
func (t *Tree) Hello(h *harnessv1.Hello, now time.Time) {
	t.touch(now)
	t.helloed = true
	t.harnessID = h.GetHarnessId()
	t.harnessKind = h.GetHarnessKind()
	t.harnessVer = h.GetHarnessVersion()
	c := h.GetCapabilities()
	t.caps = Capabilities{
		SubagentTools:          c.GetSubagentTools(),
		SubagentState:          c.GetSubagentState(),
		ExactParentLinks:       c.GetExactParentLinks(),
		PermissionRequests:     c.GetPermissionRequests(),
		QuestionRequests:       c.GetQuestionRequests(),
		ProjectPermissionRules: c.GetProjectPermissionRules(),
		LiveMcpServers:         c.GetLiveMcpServers(),
		LiveSessionContext:     c.GetLiveSessionContext(),
		RepoClones:             c.GetRepoClones(),
		SessionGoal:            c.GetSessionGoal(),
		AgentModel:             c.GetAgentModel(),
		AgentProvider:          c.GetAgentProvider(),
		ModelCallActivity:      c.GetModelCallActivity(),
		CompactionEvents:       c.GetCompactionEvents(),
		CwdEvents:              c.GetCwdEvents(),
		WorktreeEvents:         c.GetWorktreeEvents(),
		TaskEvents:             c.GetTaskEvents(),
		ProgressEvents:         c.GetProgressEvents(),
		HookNames:              append([]string(nil), c.GetHookNames()...),
		AllowedTools:           append([]string(nil), c.GetAllowedTools()...),
		StructuredOutput:       c.GetStructuredOutput(),
	}
}

// Sweep removes finished sub-agents from the tree once FinishedAgentTTL has
// passed since they reached their terminal state (IMM-2584), and returns how
// many it removed. A root (no parent) is never removed, nor is an agent that
// is not STOPPED or FAILED, nor one something live still names: an agent
// that has it as parent (so a finished parent outlives its children), or a
// held permission request or question. Its stream goes with it, so the
// tree's memory follows the live agents. Events already delivered to
// subscribers are the hub's and are untouched. Sweep changes no liveness.
func (t *Tree) Sweep(now time.Time) int {
	removed := 0
	for again := true; again; {
		again = false
		parents := make(map[string]bool, len(t.agents))
		for _, a := range t.agents {
			parents[a.parentID] = true
		}
		for id, a := range t.agents {
			if a.parentID == "" || !a.terminal() || parents[id] {
				continue
			}
			if len(a.permissions) > 0 || len(a.questions) > 0 {
				continue
			}
			if now.Sub(a.stateAt) < FinishedAgentTTL {
				continue
			}
			delete(t.agents, id)
			delete(t.streams, id)
			removed++
			again = true
		}
	}
	return removed
}

// Why Retire refuses an agent.
var (
	// ErrNoAgent: the tree holds no agent with that id (it may be swept already).
	ErrNoAgent = errors.New("state: no such agent")
	// ErrNotRetirable: a root, an agent that has not finished, or one a live
	// sub-agent still hangs under (a finished agent holds no request).
	ErrNotRetirable = errors.New("state: only a finished sub-agent with no running sub-agent can be retired")
)

// Retire removes a finished sub-agent now, as Sweep does after
// FinishedAgentTTL, for a person who dismissed it (IMM-2625). The agent must
// be STOPPED or FAILED, not a root, and have no descendant that is not itself finished; its finished
// descendants go with it. A snapshot that still lists a retired agent does
// not bring it back, and events already delivered to subscribers are
// untouched, so the session's stream keeps them. It returns
// ErrNoAgent or ErrNotRetirable.
func (t *Tree) Retire(id string) error {
	a := t.agents[id]
	if a == nil {
		return ErrNoAgent
	}
	if a.parentID == "" || !a.terminal() {
		return ErrNotRetirable
	}
	var doomed []string
	var walk func(parent string) bool
	walk = func(parent string) bool {
		for cid, c := range t.agents {
			if c.parentID != parent {
				continue
			}
			if !c.terminal() {
				return false
			}
			doomed = append(doomed, cid)
			if !walk(cid) {
				return false
			}
		}
		return true
	}
	if !walk(id) {
		return ErrNotRetirable
	}
	if t.retired == nil {
		t.retired = make(map[string]bool)
	}
	for _, d := range append(doomed, id) {
		delete(t.agents, d)
		// The stream stays, so the applied seq still drops a duplicate.
		t.retired[d] = true
	}
	return nil
}

// Heartbeat records that a message arrived (rule 6).
func (t *Tree) Heartbeat(now time.Time) {
	t.touch(now)
}

func (t *Tree) stream(id string) *stream {
	s := t.streams[id]
	if s == nil {
		s = &stream{pending: make(map[uint64]pending)}
		t.streams[id] = s
	}
	return s
}

// Apply consumes one agent event (rules 1 to 5). It always refreshes
// liveness. It returns ErrMalformed when the event has no slot and
// ErrInvalidEvent when its content is invalid; a duplicate or an ignorable
// event returns nil.
func (t *Tree) Apply(ev *harnessv1.AgentEvent, now time.Time) error {
	t.touch(now)
	if ev.GetAgentId() == "" || ev.GetSeq() == 0 {
		return ErrMalformed
	}
	s := t.stream(ev.GetAgentId())
	if ev.GetSeq() <= s.applied {
		return nil
	}
	if _, ok := s.pending[ev.GetSeq()]; ok {
		return nil
	}
	err := validate(ev)
	s.pending[ev.GetSeq()] = pending{ev: ev, invalid: err != nil}
	t.drainAll(now)
	return err
}

// validate checks the content of an event that has a slot.
func validate(ev *harnessv1.AgentEvent) error {
	_, isStart := ev.GetKind().(*harnessv1.AgentEvent_AgentStarted)
	if isStart != (ev.GetSeq() == 1) {
		return ErrInvalidEvent
	}
	switch k := ev.GetKind().(type) {
	case *harnessv1.AgentEvent_AgentStarted:
	case *harnessv1.AgentEvent_StateChanged:
		switch k.StateChanged.GetState() {
		case harnessv1.AgentState_STARTING, harnessv1.AgentState_WORKING,
			harnessv1.AgentState_IDLE, harnessv1.AgentState_AWAITING_PERMISSION:
		default:
			return ErrInvalidEvent
		}
	case *harnessv1.AgentEvent_ToolStarted:
		if k.ToolStarted.GetToolCallId() == "" {
			return ErrInvalidEvent
		}
	case *harnessv1.AgentEvent_ToolFinished:
		switch k.ToolFinished.GetStatus() {
		case harnessv1.ToolStatus_SUCCEEDED, harnessv1.ToolStatus_ERRORED, harnessv1.ToolStatus_DENIED:
		default:
			return ErrInvalidEvent
		}
	case *harnessv1.AgentEvent_PermissionRequested:
		if k.PermissionRequested.GetRequestId() == "" || k.PermissionRequested.GetToolName() == "" {
			return ErrInvalidEvent
		}
	case *harnessv1.AgentEvent_PermissionResolved:
		if k.PermissionResolved.GetRequestId() == "" {
			return ErrInvalidEvent
		}
		switch k.PermissionResolved.GetOutcome() {
		case harnessv1.PermissionOutcome_PERMISSION_OUTCOME_ALLOWED, harnessv1.PermissionOutcome_PERMISSION_OUTCOME_DENIED,
			harnessv1.PermissionOutcome_PERMISSION_OUTCOME_CANCELLED:
		default:
			return ErrInvalidEvent
		}
	case *harnessv1.AgentEvent_QuestionAsked:
		if k.QuestionAsked.GetRequestId() == "" || len(k.QuestionAsked.GetQuestions()) == 0 {
			return ErrInvalidEvent
		}
	case *harnessv1.AgentEvent_QuestionAnswered:
		if k.QuestionAnswered.GetRequestId() == "" {
			return ErrInvalidEvent
		}
		switch k.QuestionAnswered.GetOutcome() {
		case harnessv1.QuestionOutcome_QUESTION_OUTCOME_ANSWERED, harnessv1.QuestionOutcome_QUESTION_OUTCOME_CANCELLED:
		default:
			return ErrInvalidEvent
		}
	case *harnessv1.AgentEvent_TurnStarted, *harnessv1.AgentEvent_TurnCompleted, *harnessv1.AgentEvent_Message,
		*harnessv1.AgentEvent_ProviderError, *harnessv1.AgentEvent_Progress, *harnessv1.AgentEvent_Usage,
		*harnessv1.AgentEvent_Thought:
	case *harnessv1.AgentEvent_ContextUsage:
		// IMM-2455: a negative count is invalid content.
		if k.ContextUsage.GetUsedTokens() < 0 || k.ContextUsage.GetWindowTokens() < 0 {
			return ErrInvalidEvent
		}
	case *harnessv1.AgentEvent_BackgroundTasksChanged:
		// IMM-2926: a task with no id cannot be told from another.
		for _, bt := range k.BackgroundTasksChanged.GetTasks() {
			if bt.GetTaskId() == "" {
				return ErrInvalidEvent
			}
		}
	case *harnessv1.AgentEvent_AgentModelChanged:
		// IMM-2624: an unknown model is AgentStarted.model left empty.
		if k.AgentModelChanged.GetModel() == "" {
			return ErrInvalidEvent
		}
	case *harnessv1.AgentEvent_PromptConsumed:
		if k.PromptConsumed.GetPromptId() == "" {
			return ErrInvalidEvent
		}
	case *harnessv1.AgentEvent_Hook:
		if k.Hook.GetName() == "" {
			return ErrInvalidEvent
		}
	case *harnessv1.AgentEvent_Compaction:
		switch k.Compaction.GetPhase() {
		case harnessv1.CompactionPhase_COMPACTION_PHASE_STARTED, harnessv1.CompactionPhase_COMPACTION_PHASE_FINISHED:
		default:
			return ErrInvalidEvent
		}
	case *harnessv1.AgentEvent_WorkspaceChanged:
		w := k.WorkspaceChanged
		if w.GetWorktreePath() == "" && (w.GetCwd() == "" || w.GetWorktreeRemoved()) {
			return ErrInvalidEvent
		}
	case *harnessv1.AgentEvent_TaskUpdated:
		if k.TaskUpdated.GetTaskId() == "" || k.TaskUpdated.GetStatus() == harnessv1.TaskStatus_TASK_STATUS_UNSPECIFIED {
			return ErrInvalidEvent
		}
	case *harnessv1.AgentEvent_AgentFinished:
		switch k.AgentFinished.GetState() {
		case harnessv1.AgentState_STOPPED, harnessv1.AgentState_FAILED:
		default:
			return ErrInvalidEvent
		}
	default:
		return ErrInvalidEvent
	}
	return nil
}

// drainAll applies buffered events until nothing more can move. Attaching an
// agent can release its held children, so it loops until a full pass makes
// no progress. Ids are visited in sorted order so the result is
// deterministic.
func (t *Tree) drainAll(now time.Time) {
	for {
		ids := make([]string, 0, len(t.streams))
		for id, s := range t.streams {
			if len(s.pending) > 0 {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		progress := false
		for _, id := range ids {
			if t.drain(id, now) {
				progress = true
			}
		}
		if !progress {
			return
		}
	}
}

// drain applies the next events of one agent while they are in order. It
// stops at a gap, or at an AgentStarted whose parent is not attached yet
// (rule 2). It reports whether it applied anything.
func (t *Tree) drain(id string, now time.Time) bool {
	s := t.streams[id]
	progress := false
	for {
		p, ok := s.pending[s.applied+1]
		if !ok {
			return progress
		}
		if !p.invalid {
			if st, isStart := p.ev.GetKind().(*harnessv1.AgentEvent_AgentStarted); isStart {
				parent := st.AgentStarted.GetParentAgentId()
				if parent != "" && t.agents[parent] == nil {
					return progress
				}
			}
			t.applyOne(p.ev, now)
		}
		delete(s.pending, s.applied+1)
		s.applied++
		progress = true
	}
}

// applyOne applies one in-order, valid event. An event for an agent that is
// not attached, or that is already terminal, is ignored.
func (t *Tree) applyOne(ev *harnessv1.AgentEvent, now time.Time) {
	id := ev.GetAgentId()
	at := asTime(ev.GetAt())
	if st, ok := ev.GetKind().(*harnessv1.AgentEvent_AgentStarted); ok {
		if t.agents[id] != nil {
			return
		}
		s := st.AgentStarted
		t.nextOrder++
		t.agents[id] = &agent{
			id:           id,
			parentID:     s.GetParentAgentId(),
			parentToolID: s.GetParentToolCallId(),
			name:         s.GetName(),
			model:        s.GetModel(),
			provider:     s.GetProvider(),
			state:        harnessv1.AgentState_STARTING,
			stateAt:      now,
			sessionID:    s.GetSessionId(),
			background:   s.GetBackground(),
			startAt:      at,
			order:        t.nextOrder,
			lastAt:       at,
			updatedAt:    now,
		}
		return
	}
	switch ev.GetKind().(type) {
	case *harnessv1.AgentEvent_Hook, *harnessv1.AgentEvent_Progress, *harnessv1.AgentEvent_Usage,
		*harnessv1.AgentEvent_Thought, *harnessv1.AgentEvent_PromptConsumed, *harnessv1.AgentEvent_ContextUsage:
		// Observation only: the seq is consumed by drain, nothing is stored.
		return
	}
	a := t.agents[id]
	if a == nil || a.terminal() {
		return
	}
	a.lastAt = at
	a.updatedAt = now
	switch k := ev.GetKind().(type) {
	case *harnessv1.AgentEvent_StateChanged:
		a.setState(k.StateChanged.GetState(), now)
		a.activity = harnessv1.Activity_ACTIVITY_UNSPECIFIED
		if a.state == harnessv1.AgentState_WORKING {
			a.activity = k.StateChanged.GetActivity()
		}
	case *harnessv1.AgentEvent_ToolStarted:
		ts := k.ToolStarted
		a.providerError = ""
		if a.toolIndex(ts.GetToolCallId()) < 0 {
			a.tools = append(a.tools, &toolCall{
				id:           ts.GetToolCallId(),
				name:         ts.GetName(),
				inputSummary: ts.GetInputSummary(),
			})
		}
	case *harnessv1.AgentEvent_ToolFinished:
		if i := a.toolIndex(k.ToolFinished.GetToolCallId()); i >= 0 {
			a.tools = append(a.tools[:i], a.tools[i+1:]...)
		}
	case *harnessv1.AgentEvent_TurnStarted:
		a.providerError = ""
		// Only the one shape the Claude harness emits nests: a prompt's turn
		// (failPrompt) started inside a turn the CLI runs on its own, which
		// has no prompt id. One level only. Any other start while a turn is
		// open replaces it, so a turn whose TurnCompleted was lost is not
		// brought back when a later turn completes. A lost completion of an
		// unprompted turn followed by a prompt's turn still nests, and then
		// turn_open stays true until the next TurnCompleted: a known limit,
		// cosmetic, since only the live view reads it.
		a.outerTurnID, a.outerPromptID = "", ""
		if a.turnOpen && a.turnPromptID == "" && k.TurnStarted.GetPromptId() != "" && a.turnID != k.TurnStarted.GetTurnId() {
			a.outerTurnID, a.outerPromptID = a.turnID, a.turnPromptID
		}
		a.turnOpen = true
		a.turnID = k.TurnStarted.GetTurnId()
		a.turnPromptID = k.TurnStarted.GetPromptId()
	case *harnessv1.AgentEvent_TurnCompleted:
		done := k.TurnCompleted.GetTurnId()
		switch {
		case a.outerTurnID != "" && done == a.turnID:
			// The inner turn ended: the outer one is still open.
			a.turnID, a.turnPromptID = a.outerTurnID, a.outerPromptID
			a.outerTurnID, a.outerPromptID = "", ""
		case a.outerTurnID != "" && done == a.outerTurnID:
			// The outer turn ended first: the inner one is still open.
			a.outerTurnID, a.outerPromptID = "", ""
		default:
			a.turnOpen = false
			a.turnID = ""
			a.turnPromptID = ""
			a.outerTurnID, a.outerPromptID = "", ""
		}
		a.lastTurnSuccess = k.TurnCompleted.GetSuccess()
		a.lastTurnError = k.TurnCompleted.GetError()
	case *harnessv1.AgentEvent_Message:
		a.lastMessage = k.Message.GetText()
		a.providerError = ""
	case *harnessv1.AgentEvent_ProviderError:
		a.providerError = k.ProviderError.GetMessage()
	case *harnessv1.AgentEvent_Compaction:
		if k.Compaction.GetPhase() == harnessv1.CompactionPhase_COMPACTION_PHASE_STARTED {
			a.setState(harnessv1.AgentState_WORKING, now)
			a.activity = harnessv1.Activity_ACTIVITY_COMPACTING
		} else if a.activity == harnessv1.Activity_ACTIVITY_COMPACTING {
			a.activity = harnessv1.Activity_ACTIVITY_UNSPECIFIED
		}
	case *harnessv1.AgentEvent_WorkspaceChanged:
		w := k.WorkspaceChanged
		if w.GetCwd() != "" {
			a.cwd = w.GetCwd()
		}
		switch {
		case w.GetWorktreePath() == "":
		case !w.GetWorktreeRemoved():
			a.worktree = w.GetWorktreePath()
		case a.worktree == w.GetWorktreePath():
			a.worktree = ""
		}
	case *harnessv1.AgentEvent_AgentModelChanged:
		a.model = k.AgentModelChanged.GetModel()
	case *harnessv1.AgentEvent_BackgroundTasksChanged:
		// IMM-2926: REPLACE semantics, so an empty list clears them.
		a.backgroundTasks = backgroundTasksFrom(k.BackgroundTasksChanged.GetTasks())
	case *harnessv1.AgentEvent_TaskUpdated:
		u := k.TaskUpdated
		tk := a.task(u.GetTaskId())
		if tk == nil {
			tk = &task{id: u.GetTaskId()}
			a.tasks = append(a.tasks, tk)
		}
		if u.GetSubject() != "" {
			tk.subject = u.GetSubject()
		}
		tk.status = u.GetStatus()
	case *harnessv1.AgentEvent_PermissionRequested:
		// A repeated request id is the same request: the first one stands.
		if a.permission(k.PermissionRequested.GetRequestId()) == nil {
			p := permissionRequest(k.PermissionRequested, at)
			p.ListedAt = now
			a.permissions = append(a.permissions, p)
		}
	case *harnessv1.AgentEvent_PermissionResolved:
		// A resolution for a request the tree does not hold (one a snapshot
		// already dropped) is ignored.
		a.resolvePermission(k.PermissionResolved, at)
	case *harnessv1.AgentEvent_QuestionAsked:
		// A repeated request id is the same question: the first one stands.
		if a.question(k.QuestionAsked.GetRequestId()) == nil {
			q := questionRequest(k.QuestionAsked, at)
			q.ListedAt = now
			a.questions = append(a.questions, q)
		}
	case *harnessv1.AgentEvent_QuestionAnswered:
		// A close for a question the tree does not hold is ignored.
		for i, q := range a.questions {
			if q.RequestID == k.QuestionAnswered.GetRequestId() {
				a.questions = append(a.questions[:i:i], a.questions[i+1:]...)
				break
			}
		}
	case *harnessv1.AgentEvent_AgentFinished:
		a.setState(k.AgentFinished.GetState(), now)
		a.err = k.AgentFinished.GetError()
		a.tools = nil
		a.turnOpen = false
		a.turnID = ""
		a.turnPromptID = ""
		a.outerTurnID, a.outerPromptID = "", ""
		// A finished agent holds nothing; its last resolution stays as audit.
		a.permissions = nil
		a.questions = nil
	}
}

// questionRequest is the tree's copy of a wire QuestionAsked.
func questionRequest(qa *harnessv1.QuestionAsked, at time.Time) *QuestionRequest {
	out := &QuestionRequest{RequestID: qa.GetRequestId(), ToolCallID: qa.GetToolCallId(), RequestedAt: at}
	for _, q := range qa.GetQuestions() {
		cq := Question{Text: q.GetQuestion(), Header: q.GetHeader(), MultiSelect: q.GetMultiSelect()}
		for _, o := range q.GetOptions() {
			cq.Options = append(cq.Options, QuestionOption{Label: o.GetLabel(), Description: o.GetDescription()})
		}
		out.Questions = append(out.Questions, cq)
	}
	return out
}

// resolvePermission closes the held request pr names, recording how it
// ended as the agent's last resolution. It reports whether one was held.
func (a *agent) resolvePermission(pr *harnessv1.PermissionResolved, at time.Time) bool {
	for i, p := range a.permissions {
		if p.RequestID != pr.GetRequestId() {
			continue
		}
		a.permissions = append(a.permissions[:i:i], a.permissions[i+1:]...)
		a.lastPermission = &PermissionResolution{
			RequestID:  p.RequestID,
			ToolCallID: p.ToolCallID,
			ToolName:   p.ToolName,
			Outcome:    pr.GetOutcome(),
			Answer:     resolvedAnswer(pr, p.Answer, at),
			ResolvedAt: at,
		}
		return true
	}
	return false
}

// resolvedAnswer is the audit of a closed request (IMM-2011), following the
// harness's PermissionResolved rather than the hub's record. held is the
// answer the hub recorded, if any. A CANCELLED call had no decision applied,
// so it has no answer. Otherwise the answer is the one the resolution names
// (answered_by and answerer), with the hub's send time when the hub's
// record is that same answer; a harness that names none falls back to the
// hub's record. Either way Allow is the outcome, so an allow the harness
// turned into a denial (a bad updated_input) is audited as the denial it
// was.
func resolvedAnswer(pr *harnessv1.PermissionResolved, held *PermissionAnswer, at time.Time) *PermissionAnswer {
	if pr.GetOutcome() == harnessv1.PermissionOutcome_PERMISSION_OUTCOME_CANCELLED {
		return nil
	}
	allow := pr.GetOutcome() == harnessv1.PermissionOutcome_PERMISSION_OUTCOME_ALLOWED
	if by := pr.GetAnsweredBy(); by != harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_UNSPECIFIED {
		out := &PermissionAnswer{AnsweredBy: by, Answerer: pr.GetAnswerer(), Allow: allow, At: at}
		if held != nil && held.AnsweredBy == by && held.Answerer == pr.GetAnswerer() {
			out.At = held.At
		}
		return out
	}
	if held == nil {
		return nil
	}
	out := *held
	out.Allow = allow
	return &out
}

// permissionRequest is the tree's copy of a wire PermissionRequested.
func permissionRequest(pr *harnessv1.PermissionRequested, at time.Time) *PermissionRequest {
	out := &PermissionRequest{
		RequestID:          pr.GetRequestId(),
		ToolCallID:         pr.GetToolCallId(),
		ToolName:           pr.GetToolName(),
		InputJSON:          pr.GetInputJson(),
		InputTruncated:     pr.GetInputTruncated(),
		TargetRealPath:     pr.GetTargetRealPath(),
		CwdRealPath:        pr.GetCwdRealPath(),
		TargetRootRealPath: pr.GetTargetRootRealPath(),
		RequestedAt:        at,
	}
	for _, sg := range pr.GetSuggestions() {
		out.Suggestions = append(out.Suggestions, PermissionSuggestion{ID: sg.GetSuggestionId(), Allow: sg.GetAllow(), Rule: sg.GetRule(), ToolName: sg.GetToolName(), RuleContent: sg.GetRuleContent()})
	}
	return out
}

// ApplySnapshot merges a snapshot into the tree (rule 7), then applies any
// buffered events it released. It always refreshes liveness, and returns
// ErrInvalidSnapshot, changing nothing else, when the snapshot is invalid.
func (t *Tree) ApplySnapshot(snap *harnessv1.Snapshot, now time.Time) error {
	t.touch(now)
	if snap == nil {
		return ErrInvalidSnapshot
	}
	listed := make(map[string]bool, len(snap.GetAgents()))
	for _, n := range snap.GetAgents() {
		if n.GetAgentId() == "" || listed[n.GetAgentId()] {
			return ErrInvalidSnapshot
		}
		switch n.GetState() {
		case harnessv1.AgentState_AGENT_STATE_UNSPECIFIED, harnessv1.AgentState_LOST:
			return ErrInvalidSnapshot
		}
		listed[n.GetAgentId()] = true
	}
	// covered reports whether something that happened at at is reflected
	// by the snapshot. With no taken_at the snapshot covers everything.
	takenAt := asTime(snap.GetTakenAt())
	covered := func(at time.Time) bool {
		return snap.GetTakenAt() == nil || !at.After(takenAt)
	}

	// An absent agent is kept only when its latest applied event happened
	// after the snapshot was taken. A dropped agent loses its buffer too.
	for id, a := range t.agents {
		if !listed[id] && covered(a.lastAt) {
			delete(t.agents, id)
			delete(t.streams, id)
		}
	}
	// Buffered events of ids that are neither listed nor attached (held
	// agents, or ids never started) are discarded when covered.
	for id, s := range t.streams {
		if listed[id] || t.agents[id] != nil {
			continue
		}
		for seq, p := range s.pending {
			if covered(asTime(p.ev.GetAt())) {
				delete(s.pending, seq)
			}
		}
	}

	for _, n := range snap.GetAgents() {
		id := n.GetAgentId()
		if t.retired[id] {
			continue // dismissed by a person (Retire)
		}
		s := t.stream(id)
		if n.GetLastSeq() < s.applied {
			continue // the applied state is newer (rule 7)
		}
		old := t.agents[id]
		a := &agent{
			id:              id,
			parentID:        n.GetParentAgentId(),
			parentToolID:    n.GetParentToolCallId(),
			name:            n.GetName(),
			model:           n.GetModel(),
			provider:        n.GetProvider(),
			state:           n.GetState(),
			stateAt:         now,
			activity:        n.GetActivity(),
			sessionID:       n.GetSessionId(),
			background:      n.GetBackground(),
			cwd:             n.GetCwd(),
			worktree:        n.GetWorktreePath(),
			backgroundTasks: backgroundTasksFrom(n.GetBackgroundTasks()),
			lastAt:          asTime(n.GetUpdatedAt()),
			updatedAt:       now,
		}
		if old != nil {
			// The node has no turn, message or error fields, so those carry
			// over from what the events said.
			a.startAt, a.order = old.startAt, old.order
			if old.state == a.state {
				// A resync that leaves the state as it was does not
				// restart its clock.
				a.stateAt = old.stateAt
			}
			a.turnOpen, a.turnID, a.turnPromptID = old.turnOpen, old.turnID, old.turnPromptID
			a.outerTurnID, a.outerPromptID = old.outerTurnID, old.outerPromptID
			a.lastTurnSuccess, a.lastTurnError = old.lastTurnSuccess, old.lastTurnError
			a.lastMessage, a.err = old.lastMessage, old.err
			a.providerError = old.providerError
			a.lastPermission = old.lastPermission
		} else {
			t.nextOrder++
			a.order = t.nextOrder
		}
		if !a.terminal() {
			for _, tc := range n.GetToolsInFlight() {
				if tc.GetToolCallId() == "" || a.toolIndex(tc.GetToolCallId()) >= 0 {
					continue
				}
				a.tools = append(a.tools, &toolCall{id: tc.GetToolCallId(), name: tc.GetName()})
			}
		}
		for _, tk := range n.GetTasks() {
			if tk.GetTaskId() == "" || a.task(tk.GetTaskId()) != nil {
				continue
			}
			a.tasks = append(a.tasks, &task{id: tk.GetTaskId(), subject: tk.GetSubject(), status: tk.GetStatus()})
		}
		a.permissions = snapshotPermissions(n, old, a.terminal(), now)
		a.questions = snapshotQuestions(n, old, a.terminal(), now)
		t.agents[id] = a
		s.applied = n.GetLastSeq()
		for seq := range s.pending {
			if seq <= s.applied {
				delete(s.pending, seq)
			}
		}
	}
	t.drainAll(now)
	return nil
}

// snapshotPermissions is a snapshot node's held requests (rule 7,
// IMM-2063). The node's pending_permissions are authoritative: a request the
// tree already held keeps its RequestedAt and ListedAt (so a resync never
// resets its deadline, IMM-2012) but not its Answer, because a request still
// listed after the hub answered it means the harness never got the answer
// (it went down a stream that was then replaced), so it must be answerable
// again. A node that lists none but still reads
// AWAITING_PERMISSION, as from a harness that does not fill the field, keeps
// the requests the tree held rather than leaving a waiting agent with
// nothing to answer. A node that lists a held question but no request is
// waiting on the question, so the requests are dropped (keepHeld).
func snapshotPermissions(n *harnessv1.AgentNode, old *agent, terminal bool, now time.Time) []*PermissionRequest {
	if terminal {
		return nil
	}
	listed := n.GetPendingPermissions()
	if len(listed) == 0 {
		if !keepHeld(n, old) {
			return nil
		}
		return old.permissions
	}
	out := make([]*PermissionRequest, 0, len(listed))
	seen := make(map[string]bool, len(listed))
	for _, pr := range listed {
		if pr.GetRequestId() == "" || pr.GetToolName() == "" || seen[pr.GetRequestId()] {
			continue
		}
		seen[pr.GetRequestId()] = true
		p := permissionRequest(pr, now)
		p.ListedAt = now
		if old != nil {
			if prev := old.permission(pr.GetRequestId()); prev != nil {
				p.RequestedAt, p.ListedAt = prev.RequestedAt, prev.ListedAt
			}
		}
		out = append(out, p)
	}
	return out
}

// keepHeld reports whether a snapshot node that lists none of one kind of
// held item keeps the tree's: only when it lists no held item of either kind
// (permission requests or questions) yet reads AWAITING_PERMISSION, which is
// a harness that does not fill the fields.
func keepHeld(n *harnessv1.AgentNode, old *agent) bool {
	return old != nil && n.GetState() == harnessv1.AgentState_AWAITING_PERMISSION &&
		len(n.GetPendingPermissions()) == 0 && len(n.GetPendingQuestions()) == 0
}

// snapshotQuestions is a snapshot node's held questions (rule 7, IMM-2015),
// by the rules snapshotPermissions applies to requests: the node's
// pending_questions are authoritative, a question the tree already held
// keeps its RequestedAt and ListedAt (so a resync never resets its deadline,
// IMM-2177) but not its Answer (still listed means the harness
// never got the answer), and a node that lists no held item at all but
// reads AWAITING_PERMISSION keeps the tree's.
func snapshotQuestions(n *harnessv1.AgentNode, old *agent, terminal bool, now time.Time) []*QuestionRequest {
	if terminal {
		return nil
	}
	listed := n.GetPendingQuestions()
	if len(listed) == 0 {
		if !keepHeld(n, old) {
			return nil
		}
		return old.questions
	}
	out := make([]*QuestionRequest, 0, len(listed))
	seen := make(map[string]bool, len(listed))
	for _, qa := range listed {
		if qa.GetRequestId() == "" || len(qa.GetQuestions()) == 0 || seen[qa.GetRequestId()] {
			continue
		}
		seen[qa.GetRequestId()] = true
		q := questionRequest(qa, now)
		q.ListedAt = now
		if old != nil {
			if prev := old.question(qa.GetRequestId()); prev != nil {
				q.RequestedAt, q.ListedAt = prev.RequestedAt, prev.ListedAt
			}
		}
		out = append(out, q)
	}
	return out
}

// View is a detached copy of the tree as Huddle should show it at one
// moment.
type View struct {
	// Helloed is true once a Hello has been received.
	Helloed        bool
	HarnessID      string
	HarnessKind    string
	HarnessVersion string
	// Capabilities are all false before Hello (rule 8).
	Capabilities Capabilities
	// Lost is true when nothing has arrived for longer than the liveness
	// timeout (rule 6). A tree that has never received anything is not
	// lost.
	Lost bool
	// LostSince is when the tree went lost: the last contact plus the
	// liveness timeout. Zero unless Lost (IMM-2153).
	LostSince time.Time
	// Gap is true while any event is buffered waiting for a missing seq or
	// held waiting for an unknown parent (rules 1 and 2).
	Gap bool
	// Roots are the agents with no parent in the tree, ordered by start.
	// An agent whose parent was dropped by a snapshot is shown as a root.
	Roots []*Node
}

// Node is one agent of a View.
type Node struct {
	ID               string
	ParentID         string
	ParentToolCallID string
	Name             string
	Model            string
	Provider         string
	// State is the displayed state (rules 5 and 6).
	State harnessv1.AgentState
	// StoredState is the last state an event or snapshot set, which View
	// shows again once the harness is live.
	StoredState harnessv1.AgentState
	// StateSince is when the agent entered the shown State, on the hub's
	// clock (IMM-2153): when the tree went lost for LOST, else when the tree
	// first held StoredState (an AgentStarted, or the event or snapshot that
	// changed it). A WORKING shown only because a tool is in flight counts
	// from StoredState too.
	StateSince time.Time
	// Activity is what the agent is doing while WORKING: TOOL while a tool is
	// in flight, else the last StateChanged.activity, else UNSPECIFIED.
	Activity harnessv1.Activity
	// SessionID is AgentStarted.session_id, opaque to Huddle; Background is
	// AgentStarted.background, the harness's own concept.
	SessionID  string
	Background bool
	Terminal   bool
	Error      string
	LastSeq    uint64
	UpdatedAt  time.Time

	TurnOpen        bool
	TurnID          string
	TurnPromptID    string
	LastTurnSuccess bool
	LastTurnError   string
	LastMessage     string
	// ProviderError is the latest ProviderError's message since the agent
	// last produced a Message or ToolStarted or started a turn: non-empty
	// while its provider is failing.
	ProviderError string
	// Cwd and WorktreePath are the agent's working directory and worktree,
	// empty when not reported (see Capabilities); Tasks is its task list in
	// creation order (rule 9).
	Cwd          string
	WorktreePath string
	Tasks        []Task
	// BackgroundTasks are the agent's live background tasks as the latest
	// BackgroundTasksChanged set them (IMM-2926); empty when none is live, and
	// while the agent is LOST or finished.
	BackgroundTasks []BackgroundTask

	// Tools are the in-flight tools, in start order.
	Tools []Tool
	// Children are the sub-agents, ordered by start.
	Children []*Node
	// PermissionRequests are the calls the agent is holding for a human
	// decision (IMM-2063), in request order; empty when none is. One with an
	// Answer was decided and awaits the harness's confirmation. The agent
	// reads AWAITING_PERMISSION, as the harness stated, until the last of
	// them is closed. A LOST agent lists none (rule 6, IMM-2011).
	// LastPermission is how the latest closed one ended, with the audit of
	// who answered it; nil before any.
	PermissionRequests []PermissionRequest
	LastPermission     *PermissionResolution
	// QuestionRequests are the questions the agent is holding for a person's
	// answer (IMM-2015), in request order; empty when none is, and while the
	// agent is LOST. One with an Answer was answered and awaits the harness's
	// confirmation.
	QuestionRequests []QuestionRequest
}

// BackgroundTask is one live background task of a Node (IMM-2926).
type BackgroundTask struct {
	ID          string
	Kind        harnessv1.BackgroundTaskKind
	Description string
	StartedAt   time.Time
}

// backgroundTasksFrom is the stored form of a BackgroundTasksChanged list.
func backgroundTasksFrom(in []*harnessv1.BackgroundTask) []BackgroundTask {
	var out []BackgroundTask
	for _, bt := range in {
		if bt.GetTaskId() == "" {
			continue
		}
		out = append(out, BackgroundTask{ID: bt.GetTaskId(), Kind: bt.GetKind(), Description: bt.GetDescription(), StartedAt: asTime(bt.GetStartedAt())})
	}
	return out
}

// Task is one task of a Node's task list.
type Task struct {
	ID      string
	Subject string
	Status  harnessv1.TaskStatus
}

// Tool is one in-flight tool call of a Node.
type Tool struct {
	ID           string
	Name         string
	InputSummary string
	// Status is RUNNING: only in-flight tools are listed.
	Status harnessv1.ToolStatus
	// Lost is true when the agent reads LOST: the tool was running when the
	// harness went silent, and whether it still is is unknown. ToolStatus
	// has no LOST value, so this field carries it (rule 6).
	Lost bool
}

// AppliedSeqs returns the last applied seq per agent id, so a caller can
// tell a newly attached stream which events it already has and can drop.
// It covers every id with an applied seq, started or not; an id with
// nothing applied is left out. Events buffered above the applied seq are
// not counted: a resend of one is dropped as a duplicate (rule 1).
func (t *Tree) AppliedSeqs() map[string]uint64 {
	out := make(map[string]uint64, len(t.streams))
	for id, s := range t.streams {
		if s.applied > 0 {
			out[id] = s.applied
		}
	}
	return out
}

// Agent finds a node anywhere in the view, or returns nil.
func (v View) Agent(id string) *Node {
	var walk func([]*Node) *Node
	walk = func(ns []*Node) *Node {
		for _, n := range ns {
			if n.ID == id {
				return n
			}
			if f := walk(n.Children); f != nil {
				return f
			}
		}
		return nil
	}
	return walk(v.Roots)
}

// lostAt reports whether nothing has arrived for longer than the liveness
// timeout as of now (rule 6).
func (t *Tree) lostAt(now time.Time) bool {
	return t.contacted && now.Sub(t.lastContact) > t.timeout
}

// View returns the tree as Huddle should show it at now.
func (t *Tree) View(now time.Time) View {
	v := View{
		Helloed:        t.helloed,
		HarnessID:      t.harnessID,
		HarnessKind:    t.harnessKind,
		HarnessVersion: t.harnessVer,
		Capabilities:   t.caps,
		Lost:           t.lostAt(now),
	}
	if v.Lost {
		v.LostSince = t.lastContact.Add(t.timeout)
	}
	// Copy the slice so the view stays detached from the tree.
	v.Capabilities.HookNames = append([]string(nil), t.caps.HookNames...)
	v.Capabilities.AllowedTools = append([]string(nil), t.caps.AllowedTools...)
	for _, s := range t.streams {
		if len(s.pending) > 0 {
			v.Gap = true
			break
		}
	}
	ordered := make([]*agent, 0, len(t.agents))
	for _, a := range t.agents {
		ordered = append(ordered, a)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if !ordered[i].startAt.Equal(ordered[j].startAt) {
			return ordered[i].startAt.Before(ordered[j].startAt)
		}
		return ordered[i].order < ordered[j].order
	})
	nodes := make(map[string]*Node, len(ordered))
	for _, a := range ordered {
		nodes[a.id] = t.node(a, v.Lost)
	}
	for _, a := range ordered {
		if p := nodes[a.parentID]; p != nil && a.parentID != a.id {
			p.Children = append(p.Children, nodes[a.id])
		} else {
			v.Roots = append(v.Roots, nodes[a.id])
		}
	}
	return v
}

func (t *Tree) node(a *agent, lost bool) *Node {
	n := &Node{
		ID:               a.id,
		ParentID:         a.parentID,
		ParentToolCallID: a.parentToolID,
		Name:             a.name,
		Model:            a.model,
		Provider:         a.provider,
		StoredState:      a.state,
		StateSince:       a.stateAt,
		Terminal:         a.terminal(),
		Error:            a.err,
		LastSeq:          t.streams[a.id].applied,
		UpdatedAt:        a.updatedAt,
		SessionID:        a.sessionID,
		Background:       a.background,
		TurnOpen:         a.turnOpen,
		TurnID:           a.turnID,
		TurnPromptID:     a.turnPromptID,
		LastTurnSuccess:  a.lastTurnSuccess,
		LastTurnError:    a.lastTurnError,
		LastMessage:      a.lastMessage,
		ProviderError:    a.providerError,
		Cwd:              a.cwd,
		WorktreePath:     a.worktree,
	}
	// A LOST agent's tasks are as unknowable as its requests (IMM-2926), and
	// a finished agent has none: nothing is left running under it.
	if len(a.backgroundTasks) > 0 && !lost && !n.Terminal {
		n.BackgroundTasks = append([]BackgroundTask(nil), a.backgroundTasks...)
	}
	// A LOST agent offers no request (IMM-2011): its harness may have died
	// holding them, and nobody can answer a dead session. They are kept,
	// like every stored state, so the next message restores them if the
	// harness was only slow.
	if !(lost && !n.Terminal) {
		for _, p := range a.permissions {
			n.PermissionRequests = append(n.PermissionRequests, p.clone())
		}
		for _, q := range a.questions {
			n.QuestionRequests = append(n.QuestionRequests, q.clone())
		}
	}
	if a.lastPermission != nil {
		lp := *a.lastPermission
		lp.Answer = lp.Answer.clone()
		n.LastPermission = &lp
	}
	for _, tk := range a.tasks {
		n.Tasks = append(n.Tasks, Task{ID: tk.id, Subject: tk.subject, Status: tk.status})
	}
	agentLost := lost && !n.Terminal
	switch {
	case agentLost:
		n.State = harnessv1.AgentState_LOST
		n.StateSince = t.lastContact.Add(t.timeout)
	case len(a.tools) > 0 && a.state != harnessv1.AgentState_AWAITING_PERMISSION:
		n.State = harnessv1.AgentState_WORKING
	default:
		n.State = a.state
	}
	// Activity is reported only while WORKING: TOOL while a tool is in flight,
	// else the last StateChanged.activity; a non-WORKING state leaves it
	// UNSPECIFIED.
	if n.State == harnessv1.AgentState_WORKING {
		n.Activity = a.activity
		if len(a.tools) > 0 {
			n.Activity = harnessv1.Activity_ACTIVITY_TOOL
		}
	}
	for _, tc := range a.tools {
		n.Tools = append(n.Tools, Tool{
			ID:           tc.id,
			Name:         tc.name,
			InputSummary: tc.inputSummary,
			Status:       harnessv1.ToolStatus_RUNNING,
			Lost:         agentLost,
		})
	}
	return n
}

// clone is a detached copy of p, for View.
func (p *PermissionRequest) clone() PermissionRequest {
	c := *p
	c.Suggestions = append([]PermissionSuggestion(nil), p.Suggestions...)
	c.Answer = p.Answer.clone()
	return c
}

func (a *PermissionAnswer) clone() *PermissionAnswer {
	if a == nil {
		return nil
	}
	c := *a
	return &c
}

// PermissionRequestsSupported reports whether the harness's Hello
// advertised permission_requests (rule 8): false before any Hello.
func (t *Tree) PermissionRequestsSupported() bool { return t.caps.PermissionRequests }

// AnswerPermission records the hub's answer on the held request with this
// id, which then cannot be answered again until a snapshot says the harness
// never got it. It reports false, changing nothing, when no agent holds the
// request, it is already answered, or the harness is lost as of answer.At
// (rule 6, IMM-2011): a request a LOST agent holds is not offered, so it is
// not answerable either. Terminal agents hold none. The request stays
// listed until the harness's PermissionResolved, and the agent's state
// stays the harness's to set.
func (t *Tree) AnswerPermission(requestID string, answer PermissionAnswer) bool {
	if t.lostAt(answer.At) {
		return false
	}
	p := t.heldPermission(requestID)
	if p == nil || p.Answer != nil {
		return false
	}
	p.Answer = &answer
	return true
}

// UnanswerPermission drops the hub's answer from the held request with this
// id, for an answer that never reached the harness (the send failed), so it
// can be answered again. It reports whether it changed anything.
func (t *Tree) UnanswerPermission(requestID string) bool {
	p := t.heldPermission(requestID)
	if p == nil || p.Answer == nil {
		return false
	}
	p.Answer = nil
	return true
}

func (t *Tree) heldPermission(requestID string) *PermissionRequest {
	if requestID == "" {
		return nil
	}
	for _, a := range t.agents {
		if a == nil || a.terminal() {
			continue
		}
		if p := a.permission(requestID); p != nil {
			return p
		}
	}
	return nil
}

// clone is a detached copy of q, for View.
func (q *QuestionRequest) clone() QuestionRequest {
	c := *q
	c.Questions = make([]Question, len(q.Questions))
	for i, qq := range q.Questions {
		qq.Options = append([]QuestionOption(nil), qq.Options...)
		c.Questions[i] = qq
	}
	if q.Answer != nil {
		a := *q.Answer
		c.Answer = &a
	}
	return c
}

// QuestionRequestsSupported reports whether the harness's Hello advertised
// question_requests (rule 8): false before any Hello.
func (t *Tree) QuestionRequestsSupported() bool { return t.caps.QuestionRequests }

// AnswerQuestion records the hub's answer on the held question with this
// id, which then cannot be answered again until a snapshot says the harness
// never got it. It reports false, changing nothing, when no agent holds the
// question, it is already answered, or the harness is lost as of answer.At
// (rule 6), exactly as AnswerPermission does.
func (t *Tree) AnswerQuestion(requestID string, answer QuestionAnswerAudit) bool {
	if t.lostAt(answer.At) {
		return false
	}
	q := t.heldQuestion(requestID)
	if q == nil || q.Answer != nil {
		return false
	}
	q.Answer = &answer
	return true
}

// UnanswerQuestion drops the hub's answer from the held question with this
// id, for an answer that never reached the harness, so it can be answered
// again. It reports whether it changed anything.
func (t *Tree) UnanswerQuestion(requestID string) bool {
	q := t.heldQuestion(requestID)
	if q == nil || q.Answer == nil {
		return false
	}
	q.Answer = nil
	return true
}

func (t *Tree) heldQuestion(requestID string) *QuestionRequest {
	if requestID == "" {
		return nil
	}
	for _, a := range t.agents {
		if a == nil || a.terminal() {
			continue
		}
		if q := a.question(requestID); q != nil {
			return q
		}
	}
	return nil
}
