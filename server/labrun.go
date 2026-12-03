package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/state"
)

// labPrompt is one prompt sent in a run.
type labPrompt struct {
	n           int
	id, text    string
	sentAt      time.Time
	turnID      string
	completedAt time.Time
	done, ok    bool
	// author is who sent a session's message (created_by).
	author string
	// queued is set while a follow-up waits for a provider slot
	// (IMM-2017), and while the agent has not taken in a session's
	// message, sent to the harness or not (IMM-2209).
	queued bool
	// sent and consumedAt are a session's (IMM-2209): whether the
	// message was sent to this launch's harness, and when the agent took
	// it in (zero until then).
	sent       bool
	consumedAt time.Time
	// withdrawn: a person cancelled the message while it was queued and
	// not sent (IMM-2786). It is done and failed (failure "cancelled"), is
	// marked sent so nothing sends it, and does not count as one the agent
	// never took in.
	withdrawn bool
	// priority orders a session's unsent messages (IMM-2025): the
	// highest goes first, ties by n. "Process next" raises it. Zero for a
	// message nobody moved.
	priority int64
	// startedLive: its TurnStarted came before the session decided to
	// end, so the agent was running it. startSkipped: that TurnStarted's
	// turn-id write waited for PromptConsumed. A session's (IMM-2209).
	startedLive, startSkipped bool
	// schema is a session message's output schema (IMM-2191), nil for
	// an unstructured message. Once its turn
	// completes, structured is the turn's structured value (nil when it has
	// none), and turnError and failure say why a failed turn failed.
	schema *outputSchema
	// temperature is a session message's sampling temperature
	// (IMM-2219), nil for the provider's default.
	temperature *float64
	structured  json.RawMessage
	turnError   string
	failure     string
	// key and hash are a session message's idempotency key and
	// request hash (IMM-2218), empty for a message sent without one and
	key  string
	hash []byte
	// reply is a session message's reply text once its turn has
	// succeeded (IMM-2212): the root agent's last Message in that turn,
	// empty for a failed turn or one with no text.
	reply string
	// fresh is a session message's (IMM-2221): its turn runs with
	// none of the session's earlier turns.
	fresh bool
	// attachments are a session message's attachments (IMM-2220),
	// in order; each one's data is dropped once the message is sent to the
	// harness.
	attachments []promptAttachment
}

// labPromptReq is one follow-up prompt for the run goroutine; it answers on
// reply, which holds one.
type labPromptReq struct {
	text, author string
	// schema is a session message's output schema (IMM-2191).
	schema *outputSchema
	// temperature is a session message's temperature (IMM-2219).
	temperature *float64
	// fresh is a session message's (IMM-2221); only sessions set it.
	fresh bool
	// keyed is a session message's idempotency key and request hash
	// (IMM-2218); only sessions set it.
	keyed keyedSend
	// attachments are a session message's attachments (IMM-2220);
	attachments []promptAttachment
	reply       chan labPromptResult
}

type labPromptResult struct {
	prompt LabPrompt
	err    error
	// replay is the message a session already holds under the
	// request's idempotency key (IMM-2218), which answers it instead of a
	// new one: nothing was accepted.
	replay *ConversationMessage
}

// Why a prompt was refused or failed.
var (
	errLabRunEnded     = errors.New("the run has finished")
	errLabPromptFailed = errors.New("the prompt could not be sent, and the run was stopped")
)

// labBatch is how many events make the writer flush without waiting.
const labBatch = 128

// labTurnEnd is what record saw that the run must act on.
type labTurnEnd int

const (
	labNothing labTurnEnd = iota
	// labIdle: the latest prompt's turn completed; the run waits for the
	// next prompt.
	labIdle
	// labAnswered: a one-shot run's prompt was answered.
	labAnswered
	// labTurnCap: the latest prompt's turn completed and it was the last
	// one the turn cap allows.
	labTurnCap
	// labToolCap: the harness started more tool calls than the cap allows
	// after the latest prompt.
	labToolCap
	// labProviderErrors: the provider failed MaxProviderErrors times in a
	// row within one turn.
	labProviderErrors
)

// api is the API form of p.
func (p labPrompt) api() LabPrompt {
	out := LabPrompt{N: p.n, PromptID: p.id, Prompt: p.text, SentAt: p.sentAt, TurnID: p.turnID, author: p.author, Queued: p.queued, consumedAt: p.consumedAt, fresh: p.fresh}
	for _, im := range p.attachments {
		out.attachments = append(out.attachments, im.stored)
	}
	if p.schema != nil {
		out.outputSchema = p.schema.raw
	}
	out.temperature = p.temperature
	if p.done {
		t, ok := p.completedAt, p.ok
		out.CompletedAt, out.Success = &t, &ok
		out.structured, out.turnError, out.failure, out.reply = p.structured, p.turnError, p.failure, p.reply
	}
	return out
}

// labEventKind is the coarse class a stored event is filed under.
func labEventKind(m *harnessv1.FromHarness) string {
	switch {
	case m.GetHello() != nil:
		return "hello"
	case m.GetHeartbeat() != nil:
		return "heartbeat"
	case m.GetSnapshot() != nil:
		return "snapshot"
	}
	ev := m.GetAgentEvent()
	if ev == nil {
		return "unknown"
	}
	switch ev.GetKind().(type) {
	case *harnessv1.AgentEvent_AgentStarted:
		return "agent_started"
	case *harnessv1.AgentEvent_StateChanged:
		return "state_changed"
	case *harnessv1.AgentEvent_ToolStarted:
		return "tool_started"
	case *harnessv1.AgentEvent_ToolFinished:
		return "tool_finished"
	case *harnessv1.AgentEvent_TurnStarted:
		return "turn_started"
	case *harnessv1.AgentEvent_TurnCompleted:
		return "turn_completed"
	case *harnessv1.AgentEvent_Message:
		return "message"
	case *harnessv1.AgentEvent_AgentFinished:
		return "agent_finished"
	case *harnessv1.AgentEvent_Hook:
		return "hook"
	case *harnessv1.AgentEvent_ProviderError:
		return "provider_error"
	case *harnessv1.AgentEvent_Compaction:
		return "compaction"
	case *harnessv1.AgentEvent_WorkspaceChanged:
		return "workspace_changed"
	case *harnessv1.AgentEvent_TaskUpdated:
		return "task_updated"
	case *harnessv1.AgentEvent_Progress:
		return "progress"
	case *harnessv1.AgentEvent_PermissionRequested:
		return "permission_requested"
	case *harnessv1.AgentEvent_PermissionResolved:
		return "permission_resolved"
	case *harnessv1.AgentEvent_Thought:
		return "thought"
	case *harnessv1.AgentEvent_QuestionAsked:
		return "question_asked"
	case *harnessv1.AgentEvent_QuestionAnswered:
		return "question_answered"
	case *harnessv1.AgentEvent_Usage:
		return "usage"
	case *harnessv1.AgentEvent_ContextUsage:
		return contextUsageKind
	case *harnessv1.AgentEvent_PromptConsumed:
		return "prompt_consumed"
	case *harnessv1.AgentEvent_AgentModelChanged:
		return "agent_model_changed"
	case *harnessv1.AgentEvent_BackgroundTasksChanged:
		return "background_tasks_changed"
	}
	return "unknown"
}

// labCounter folds a run's events into its summary. An agent event seen
// twice (the same agent and seq, as a reconnect can resend) counts once.
type labCounter struct {
	seen      map[string]bool
	subAgents map[string]bool
	lastMsg   map[string]labMessage
	order     int
	// turns are the turn ids whose TurnCompleted was counted (IMM-2209):
	// the prompts folded into one turn each get a TurnCompleted under its
	// id, and the turn counts once.
	turns map[string]bool
	// lastProvider is the latest ProviderError's text, scrubbed.
	lastProvider string
	s            LabRunSummary
}

type labMessage struct {
	text  string
	order int
}

func newLabCounter() labCounter {
	return labCounter{
		seen: map[string]bool{}, subAgents: map[string]bool{}, lastMsg: map[string]labMessage{}, turns: map[string]bool{},
		s: LabRunSummary{Errors: []string{}},
	}
}

func (c *labCounter) addError(msg string) {
	c.s.ErrorCount++
	if len(c.s.Errors) < maxLabErrors {
		c.s.Errors = append(c.s.Errors, msg)
	}
}

func (c *labCounter) add(m *harnessv1.FromHarness, scrub labScrubber) {
	ev := m.GetAgentEvent()
	if ev == nil {
		return
	}
	key := fmt.Sprintf("%s\x00%d", ev.GetAgentId(), ev.GetSeq())
	if c.seen[key] {
		return
	}
	c.seen[key] = true
	agent := ev.GetAgentId()
	switch k := ev.GetKind().(type) {
	case *harnessv1.AgentEvent_AgentStarted:
		if k.AgentStarted.GetParentAgentId() != "" && !c.subAgents[agent] {
			c.subAgents[agent] = true
			c.s.SubAgents++
		}
	case *harnessv1.AgentEvent_ToolStarted:
		c.s.ToolCalls++
	case *harnessv1.AgentEvent_ProviderError:
		pe := k.ProviderError
		c.lastProvider = scrub.text(labProviderErrorText(pe))
		// A retry notice is not an error of the run: the SDK is still
		// trying. The error it gives up with is.
		if !pe.GetRetrying() {
			c.addError(c.lastProvider)
		}
	case *harnessv1.AgentEvent_ToolFinished:
		if k.ToolFinished.GetStatus() == harnessv1.ToolStatus_ERRORED {
			c.addError(scrub.text(labErrorText("tool "+k.ToolFinished.GetToolCallId()+" errored", k.ToolFinished.GetError())))
		}
	case *harnessv1.AgentEvent_TurnCompleted:
		if id := k.TurnCompleted.GetTurnId(); id != "" {
			if c.turns[id] {
				break
			}
			c.turns[id] = true
		}
		c.s.Turns++
		if !k.TurnCompleted.GetSuccess() {
			c.addError(scrub.text(labErrorText("turn "+k.TurnCompleted.GetTurnId()+" failed", k.TurnCompleted.GetError())))
		}
	case *harnessv1.AgentEvent_AgentFinished:
		if k.AgentFinished.GetState() == harnessv1.AgentState_FAILED {
			c.addError(scrub.text(labErrorText("agent "+agent+" failed", k.AgentFinished.GetError())))
		}
	case *harnessv1.AgentEvent_Hook:
		if e := k.Hook.GetError(); e != "" {
			c.addError(scrub.text(labErrorText("hook "+k.Hook.GetName(), e)))
		}
	case *harnessv1.AgentEvent_Message:
		c.order++
		c.lastMsg[agent] = labMessage{text: scrub.text(k.Message.GetText()), order: c.order}
	}
}

// labProviderErrorText is a ProviderError in a line: its message, or what
// it says of itself when the harness sent none.
func labProviderErrorText(pe *harnessv1.ProviderError) string {
	detail := pe.GetMessage()
	if detail == "" {
		var parts []string
		if k := pe.GetKind(); k != "" {
			parts = append(parts, k)
		}
		if c := pe.GetStatusCode(); c != 0 {
			parts = append(parts, fmt.Sprintf("HTTP %d", c))
		}
		detail = strings.Join(parts, ", ")
	}
	return labErrorText("provider error", detail)
}

func labErrorText(what, detail string) string {
	if detail == "" {
		return what
	}
	return what + ": " + detail
}

// summary is the counts so far, with the final answer: the last message of
// a root agent (one never started with a parent).
func (c *labCounter) summary() *LabRunSummary {
	s := c.s
	s.Errors = append([]string{}, c.s.Errors...)
	best := -1
	for agent, m := range c.lastMsg {
		if c.subAgents[agent] {
			continue
		}
		if m.order > best {
			best, s.FinalAnswer = m.order, m.text
		}
	}
	return &s
}

// labScrubber removes a run's credential, and a session's project
// secrets (IMM-2461), from everything stored or served. Secrets shorter
// than labMinSecret are not scrubbed: they would match ordinary text (and
// are no secret worth the name). The harness redacts the same way
// (harnesses/claude, its 8-character rule).
//
// Both forms also match a secret split by characters a reader may drop or
// show as nothing, and drop every NUL (labscrub.go, IMM-2216).
type labScrubber struct {
	// secrets are longest first, so a secret that contains another is
	// replaced whole before the shorter one could cut it.
	secrets []scrubSecret
}

// scrubSecret is one secret in the forms the scrub matches.
type scrubSecret struct {
	raw     string
	escaped [][]byte
	runes   []rune
}

const (
	labMinSecret = 8
	labRedacted  = "[redacted]"
)

// newLabScrubber scrubs each of secrets; an empty or short one, and a
// repeat, is left out.
//
// A multi-line secret (a PEM key, IMM-2611) also has each of its long lines
// scrubbed on its own, since a line reaches output without the rest of the
// value (runtime.SecretLines; the same rule as the harness and the local
// driver).
func newLabScrubber(secrets ...[]byte) labScrubber {
	var s labScrubber
	seen := map[string]bool{}
	add := func(secret []byte) {
		if len(secret) < labMinSecret || seen[string(secret)] {
			return
		}
		seen[string(secret)] = true
		s.secrets = append(s.secrets, newScrubSecret(secret))
	}
	for _, secret := range secrets {
		add(secret)
		for _, line := range runtime.SecretLines(string(secret)) {
			add([]byte(line))
		}
	}
	sort.SliceStable(s.secrets, func(i, j int) bool { return len(s.secrets[i].raw) > len(s.secrets[j].raw) })
	return s
}

func newScrubSecret(secret []byte) scrubSecret {
	s := scrubSecret{raw: string(secret), runes: []rune(string(secret))}
	// Inside JSON the secret appears escaped, and encoding/json and
	// protojson escape differently (HTML characters), so both forms are
	// replaced.
	html, _ := json.Marshal(string(secret))
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(string(secret))
	for _, b := range [][]byte{html, bytes.TrimSpace(plain.Bytes())} {
		inner := b[1 : len(b)-1]
		dup := false
		for _, e := range s.escaped {
			if bytes.Equal(e, inner) {
				dup = true
			}
		}
		if !dup {
			s.escaped = append(s.escaped, inner)
		}
	}
	return s
}

// text scrubs plain text.
func (s labScrubber) text(t string) string {
	if len(s.secrets) == 0 {
		return scrubSplit(t, nil, scrubText)
	}
	raws := make([]string, len(s.secrets))
	for i, x := range s.secrets {
		raws[i] = x.raw
	}
	t = redactSpans(t, raws)
	for _, x := range s.secrets {
		t = scrubSplit(t, x.runes, scrubText)
	}
	return t
}

// redactSpans replaces every occurrence of each needle with labRedacted,
// merging occurrences that overlap, of one needle or of several, into one
// span first. Replacing one needle at a time would leave the tail of a
// second that shares bytes with the first, since the first's replacement
// breaks the second's match.
func redactSpans(t string, needles []string) string {
	type span struct{ from, to int }
	var spans []span
	for _, n := range needles {
		if n == "" {
			continue
		}
		for i := 0; i < len(t); {
			j := strings.Index(t[i:], n)
			if j < 0 {
				break
			}
			spans = append(spans, span{i + j, i + j + len(n)})
			i += j + 1
		}
	}
	if len(spans) == 0 {
		return t
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].from < spans[j].from })
	var b strings.Builder
	at := 0
	cur := spans[0]
	flush := func() {
		b.WriteString(t[at:cur.from])
		b.WriteString(labRedacted)
		at = cur.to
	}
	for _, sp := range spans[1:] {
		if sp.from < cur.to {
			cur.to = max(cur.to, sp.to)
			continue
		}
		flush()
		cur = sp
	}
	flush()
	b.WriteString(t[at:])
	return b.String()
}

// json scrubs JSON text, keeping it valid.
func (s labScrubber) json(b []byte) []byte {
	if len(s.secrets) == 0 {
		in := string(b)
		if out := scrubSplit(in, nil, scrubJSON); out != in {
			return []byte(out)
		}
		return b
	}
	var escaped []string
	for _, x := range s.secrets {
		for _, e := range x.escaped {
			escaped = append(escaped, string(e))
		}
	}
	if out := redactSpans(string(b), escaped); out != string(b) {
		b = []byte(out)
	}
	for _, x := range s.secrets {
		in := string(b)
		if out := scrubSplit(in, x.runes, scrubJSON); out != in {
			b = []byte(out)
		}
	}
	return b
}

// labViewFrom converts the state machine's view to the API's.
func labViewFrom(v state.View, rules []storedRule) LabView {
	out := LabView{
		Helloed: v.Helloed, HarnessKind: v.HarnessKind, HarnessVersion: v.HarnessVersion,
		Lost: v.Lost, Gap: v.Gap, Roots: labAgents(v.Roots, v.Capabilities.PermissionRequests && v.Capabilities.ProjectPermissionRules, rules),
	}
	return out
}

// labAgents converts nodes; alwaysAllow says the harness takes project rules,
// so its permission requests list their Always allow options (IMM-2417).
func labAgents(ns []*state.Node, alwaysAllow bool, rules []storedRule) []LabAgent {
	out := make([]LabAgent, 0, len(ns))
	for _, n := range ns {
		a := LabAgent{
			ID: n.ID, ParentID: n.ParentID, ParentToolCallID: n.ParentToolCallID,
			Name: n.Name, Model: n.Model, Provider: n.Provider,
			State: n.State.String(), Activity: n.Activity.String(),
			Background: n.Background, Terminal: n.Terminal, Error: n.Error,
			TurnOpen: n.TurnOpen, LastMessage: n.LastMessage, ProviderError: n.ProviderError,
			Cwd: n.Cwd, WorktreePath: n.WorktreePath, Tasks: make([]LabTask, 0, len(n.Tasks)),
			BackgroundTasks: backgroundTasksFrom(n.BackgroundTasks, nil),
			Tools:           make([]LabTool, 0, len(n.Tools)), Children: labAgents(n.Children, alwaysAllow, rules),
			PermissionRequests: make([]LabPermissionRequest, 0, len(n.PermissionRequests)),
			QuestionRequests:   make([]LabQuestionRequest, 0, len(n.QuestionRequests)),
		}
		for _, q := range n.QuestionRequests {
			a.QuestionRequests = append(a.QuestionRequests, labQuestionRequest(q))
		}
		for _, t := range n.Tasks {
			a.Tasks = append(a.Tasks, LabTask{ID: t.ID, Subject: t.Subject, Status: t.Status.String()})
		}
		for _, t := range n.Tools {
			a.Tools = append(a.Tools, LabTool{ID: t.ID, Name: t.Name, InputSummary: t.InputSummary, Lost: t.Lost})
		}
		for _, p := range n.PermissionRequests {
			lp := LabPermissionRequest{RequestID: p.RequestID, ToolCallID: p.ToolCallID, ToolName: p.ToolName,
				InputJSON: p.InputJSON, InputTruncated: p.InputTruncated, Answered: p.Answer != nil,
				listedAt: p.ListedAt, Suggestions: make([]LabPermissionSuggestion, 0, len(p.Suggestions))}
			for _, sg := range p.Suggestions {
				lp.Suggestions = append(lp.Suggestions, LabPermissionSuggestion{ID: sg.ID, Allow: sg.Allow, Rule: sg.Rule})
			}
			lp.AlwaysAllow = []LabAlwaysAllowOption{}
			if alwaysAllow {
				lp.AlwaysAllow = alwaysAllowOptions(p, rules)
			}
			a.PermissionRequests = append(a.PermissionRequests, lp)
		}
		out = append(out, a)
	}
	return out
}
