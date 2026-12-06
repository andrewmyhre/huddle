package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/state"
)

// Test fakes for the hub: fakeLabLauncher hands out fakeLabSessions whose
// events a test scripts.

// labSecret is the provider credential every lab test seals. No response,
// stored event or summary may ever contain it.
const labSecret = "sk-ant-lab-SECRET-0123456789"

// lockedLog is a log sink safe for the run goroutines and the handlers to
// write at once.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// labClock is a clock a test moves by hand.
type labClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *labClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *labClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakeLabSession is a LabSession whose events the test sends.
type fakeLabSession struct {
	spec   runtime.Spec
	events chan *harnessv1.FromHarness
	done   chan struct{}

	mu      sync.Mutex
	prompts []string
	// schemas are the prompts' output schemas, in step with prompts: nil
	// for an unstructured one (IMM-2191).
	schemas []*structpb.Struct
	// temperatures are the prompts' temperatures, in step with prompts:
	// nil for none (IMM-2219).
	temperatures []*float64
	// freshes are the prompts' fresh flags (IMM-2221).
	freshes []bool
	// attachments are the prompts' attachments, in step with prompts (IMM-2220).
	images    [][]*harnessv1.PromptAttachment
	stops     int
	ended     bool
	eventsErr error
	view      state.View
	// viewFn, when set, computes the view instead of view, from a real
	// state.Tree for example (IMM-2201).
	viewFn func() state.View
	// onPrompt runs inside Prompt, so a test can script the answer.
	onPrompt func(s *fakeLabSession, promptID string)
	// holdStop, when set, keeps Stop from ending the session until it
	// closes, the way a harness pod takes a while to go.
	holdStop chan struct{}
	// release, when set, runs once as the session ends.
	release func()
	// exitErr is ExitErr's answer: the driver's exit status (IMM-2483).
	exitErr error
	// onStop, when set, runs in Stop before the session ends, so a fake
	// harness can fail what it holds as a real one does (IMM-2209).
	onStop func(s *fakeLabSession)
	// dispatched are the DispatchResults sent to the harness (IMM-2653).
	dispatched []*harnessv1.DispatchResult
	// agentResults are the AgentsResults sent to the harness (IMM-3097).
	agentResults []*harnessv1.AgentsResult
	// onDispatch runs as a result is handed to the session, before it is kept.
	onDispatch func()
	// mcpLists and mcpCallResults are the MCP results sent to the harness
	// (IMM-2675).
	mcpLists       []*harnessv1.McpListToolsResult
	skillBundles   []*harnessv1.SkillBundle
	mcpCallResults []*harnessv1.McpCallToolResult
	failOnce       map[string]bool
	// mcpCapable is the Hello's live_mcp_servers; mcpSets the lists given
	// to SetMcpServers (IMM-2774).
	mcpCapable bool
	mcpSets    [][]*harnessv1.McpServer
	// netSpecs are the specs given to UpdateNetwork and netErr what it
	// answers (IMM-2771).
	netSpecs []runtime.Spec
	netErr   error
	// netUnavailable is NetworkUpdatesLive false: the driver cannot update.
	netUnavailable bool
	// netBlock, when set, makes UpdateNetwork wait for its context.
	netBlock bool
	// ctxDocs are the documents given to SetSessionContext (IMM-2776).
	ctxDocs []string
	// goals are the goals given to SetSessionGoal (IMM-3058).
	goals []*harnessv1.SessionGoal
	// goalUnsupported is a harness whose Hello lacks session_goal (IMM-3075).
	goalUnsupported bool
	// ruleSets are the lists given to SetPermissionRules (IMM-2907).
	ruleSets [][]*harnessv1.PermissionRule
	// slowMcp makes SetMcpServers take that long.
	slowMcp time.Duration
}

func (s *fakeLabSession) NetworkUpdatesLive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.netUnavailable
}

func (s *fakeLabSession) UpdateNetwork(ctx context.Context, spec runtime.Spec) error {
	s.mu.Lock()
	block := s.netBlock
	s.mu.Unlock()
	if block {
		<-ctx.Done()
		return ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.netErr != nil {
		return s.netErr
	}
	s.netSpecs = append(s.netSpecs, spec)
	return nil
}

func (s *fakeLabSession) SetSessionContext(_ context.Context, md string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctxDocs = append(s.ctxDocs, md)
	return nil
}

func (s *fakeLabSession) SetSessionGoal(_ context.Context, g *harnessv1.SessionGoal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.goals = append(s.goals, g)
	return nil
}

func (s *fakeLabSession) SessionGoalUnsupported() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.goalUnsupported
}

func (s *fakeLabSession) sentGoals() []*harnessv1.SessionGoal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*harnessv1.SessionGoal(nil), s.goals...)
}

func (s *fakeLabSession) SetMcpServers(_ context.Context, servers []*harnessv1.McpServer) error {
	if s.slowMcp > 0 {
		time.Sleep(s.slowMcp)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mcpSets = append(s.mcpSets, servers)
	return nil
}

func (s *fakeLabSession) LiveMcpServersSupported() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mcpCapable
}

func (s *fakeLabSession) View() state.View {
	s.mu.Lock()
	f, v := s.viewFn, s.view
	s.mu.Unlock()
	if f != nil {
		return f()
	}
	return v
}
func (s *fakeLabSession) Events() <-chan *harnessv1.FromHarness { return s.events }
func (s *fakeLabSession) EventsErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eventsErr
}
func (s *fakeLabSession) Done() <-chan struct{} { return s.done }

func (s *fakeLabSession) ExitErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exitErr
}

func (s *fakeLabSession) Prompt(_ context.Context, promptID, text string, opts ...hub.PromptOption) error {
	var p harnessv1.Prompt
	for _, o := range opts {
		o(&p)
	}
	s.mu.Lock()
	s.prompts = append(s.prompts, promptID+"|"+text)
	s.schemas = append(s.schemas, p.GetOutputSchema())
	s.temperatures = append(s.temperatures, p.Temperature)
	s.freshes = append(s.freshes, p.GetFresh())
	s.images = append(s.images, p.GetAttachments())
	f := s.onPrompt
	s.mu.Unlock()
	if f != nil {
		f(s, promptID)
	}
	return nil
}

// Stop ends the session the way the hub does: Done, then Events closes.
func (s *fakeLabSession) Stop(context.Context) error {
	s.mu.Lock()
	s.stops++
	hold, onStop := s.holdStop, s.onStop
	s.mu.Unlock()
	if hold != nil {
		<-hold
	}
	if onStop != nil {
		onStop(s)
	}
	s.end(nil)
	return nil
}

// end closes Done and Events once; cause becomes EventsErr.
func (s *fakeLabSession) end(cause error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.ended = true
	s.eventsErr = cause
	close(s.done)
	close(s.events)
	if s.release != nil {
		s.release()
	}
}

// send queues ms on the event stream. It holds mu, as end does, so an event
// is never sent on the channel end is closing (a data race, and a panic
// once closed): events sent after the session ended are dropped, as a
// harness's would be once its stream is gone.
func (s *fakeLabSession) send(ms ...*harnessv1.FromHarness) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	for _, m := range ms {
		s.events <- m
	}
}

func (s *fakeLabSession) promptList() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.prompts...)
}

// freshList is the prompts' fresh flags, in step with promptList.
func (s *fakeLabSession) freshList() []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]bool(nil), s.freshes...)
}

// attachmentList is every prompt's images, in order.
func (s *fakeLabSession) attachmentList() [][]*harnessv1.PromptAttachment {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]*harnessv1.PromptAttachment(nil), s.images...)
}

func (s *fakeLabSession) stopCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stops
}

// fakeLabLauncher starts fakeLabSessions. Each new session gets the
// launcher's onPrompt and says Hello at once, unless noHello is set.
type fakeLabLauncher struct {
	mu       sync.Mutex
	sessions []*fakeLabSession
	err      error
	noHello  bool
	// netUnavailable makes its sessions report NetworkUpdatesLive false (IMM-2771).
	netUnavailable bool
	// caps are the capabilities its sessions' Hello advertises.
	caps      *harnessv1.Capabilities
	onPrompt  func(s *fakeLabSession, promptID string)
	onStop    func(s *fakeLabSession)
	holdStop  chan struct{}
	launchCtx []context.Context
	// serial, when set (capacity 1), holds each launch until the session
	// before it has ended, so runs sharing the test clock take turns.
	serial chan struct{}
	// liveErr is LiveHarnesses' error, when set.
	liveErr error
	// liveGate, when set, holds LiveHarnesses until it closes, so a test
	// can catch a resume part way.
	liveGate chan struct{}
	// extraLive are harnesses LiveHarnesses names for every session besides
	// the ones launched here, as another pod's during a rolling deploy.
	extraLive []string
	// sessionLive are harnesses LiveHarnesses and LiveHarnessSessions name
	// for one session each, by session id, as another server's.
	sessionLive map[string][]string
	// liveCalls and liveSetCalls count LiveHarnesses and
	// LiveHarnessSessions calls; liveSetErr is the latter's error.
	liveCalls, liveSetCalls int
	liveSetErr              error
}

func (f *fakeLabLauncher) Launch(ctx context.Context, spec runtime.Spec) (LabSession, error) {
	if f.serial != nil {
		select {
		case f.serial <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.launchCtx = append(f.launchCtx, ctx)
	if f.err != nil {
		return nil, f.err
	}
	s := &fakeLabSession{spec: spec, events: make(chan *harnessv1.FromHarness, 256), done: make(chan struct{}), onPrompt: f.onPrompt, onStop: f.onStop, holdStop: f.holdStop, netUnavailable: f.netUnavailable}
	if f.serial != nil {
		s.release = func() { <-f.serial }
	}
	f.sessions = append(f.sessions, s)
	if !f.noHello {
		s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Hello{Hello: &harnessv1.Hello{HarnessId: "h", HarnessKind: LabHarnessClaude, HarnessVersion: "1", Capabilities: f.caps}}})
	}
	return s, nil
}

// LiveHarnesses names the sessions launched for sessionID that have not
// ended (harness-<index>), as the Kubernetes driver names a session's pods;
// liveErr, when set, is its error instead.
func (f *fakeLabLauncher) LiveHarnesses(ctx context.Context, sessionID string) ([]string, error) {
	// As the Kubernetes driver's list: a context already ended lists nothing.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	gate := f.liveGate
	f.mu.Unlock()
	if gate != nil {
		<-gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.liveCalls++
	if f.liveErr != nil {
		return nil, f.liveErr
	}
	names := append([]string(nil), f.extraLive...)
	names = append(names, f.sessionLive[sessionID]...)
	for i, s := range f.sessions {
		s.mu.Lock()
		if s.spec.SessionID == sessionID && !s.ended {
			names = append(names, fmt.Sprintf("harness-%d", i))
		}
		s.mu.Unlock()
	}
	return names, nil
}

// LiveHarnessSessions maps every session launched here that has not ended
// to its harness-<index> names, plus sessionLive; liveSetErr, when set, is
// its error instead. extraLive (every session's) is not in it.
func (f *fakeLabLauncher) LiveHarnessSessions(ctx context.Context) (map[string][]string, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, true, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.liveSetCalls++
	if f.liveSetErr != nil {
		return nil, true, f.liveSetErr
	}
	out := map[string][]string{}
	for id, names := range f.sessionLive {
		out[id] = append(out[id], names...)
	}
	for i, s := range f.sessions {
		s.mu.Lock()
		if !s.ended {
			out[s.spec.SessionID] = append(out[s.spec.SessionID], fmt.Sprintf("harness-%d", i))
		}
		s.mu.Unlock()
	}
	return out, true, nil
}

func (f *fakeLabLauncher) all() []*fakeLabSession {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*fakeLabSession(nil), f.sessions...)
}

// agentEvent builds one AgentEvent message.
func agentEvent(agent string, seq uint64, kind any) *harnessv1.FromHarness {
	ev := &harnessv1.AgentEvent{AgentId: agent, Seq: seq}
	switch k := kind.(type) {
	case *harnessv1.AgentStarted:
		ev.Kind = &harnessv1.AgentEvent_AgentStarted{AgentStarted: k}
	case *harnessv1.ToolStarted:
		ev.Kind = &harnessv1.AgentEvent_ToolStarted{ToolStarted: k}
	case *harnessv1.ToolFinished:
		ev.Kind = &harnessv1.AgentEvent_ToolFinished{ToolFinished: k}
	case *harnessv1.TurnStarted:
		ev.Kind = &harnessv1.AgentEvent_TurnStarted{TurnStarted: k}
	case *harnessv1.TurnCompleted:
		ev.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: k}
	case *harnessv1.Message:
		ev.Kind = &harnessv1.AgentEvent_Message{Message: k}
	case *harnessv1.AgentFinished:
		ev.Kind = &harnessv1.AgentEvent_AgentFinished{AgentFinished: k}
	case *harnessv1.Hook:
		ev.Kind = &harnessv1.AgentEvent_Hook{Hook: k}
	case *harnessv1.ProviderError:
		ev.Kind = &harnessv1.AgentEvent_ProviderError{ProviderError: k}
	case *harnessv1.Thought:
		ev.Kind = &harnessv1.AgentEvent_Thought{Thought: k}
	case *harnessv1.Usage:
		ev.Kind = &harnessv1.AgentEvent_Usage{Usage: k}
	case *harnessv1.PromptConsumed:
		ev.Kind = &harnessv1.AgentEvent_PromptConsumed{PromptConsumed: k}
	case *harnessv1.PermissionRequested:
		ev.Kind = &harnessv1.AgentEvent_PermissionRequested{PermissionRequested: k}
	case *harnessv1.Compaction:
		ev.Kind = &harnessv1.AgentEvent_Compaction{Compaction: k}
	case *harnessv1.ContextUsage:
		ev.Kind = &harnessv1.AgentEvent_ContextUsage{ContextUsage: k}
	default:
		panic("agentEvent: unknown kind")
	}
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: ev}}
}

// scriptedAnswer is one full, successful prompt: a root agent with two
// tools and a sub-agent with one, one errored tool, one failed sub-agent,
// a duplicate (resent) event, the credential leaking into a message, a tool
// input and a hook, and 7s between prompt and completion.
func scriptedAnswer(clock *labClock) func(s *fakeLabSession, promptID string) {
	return func(s *fakeLabSession, promptID string) {
		// The harness can only leak what it was given.
		labSecret := s.spec.Env["ANTHROPIC_API_KEY"]
		toolA := agentEvent("main", 3, &harnessv1.ToolStarted{ToolCallId: "t1", Name: "Read", InputSummary: "key=" + labSecret})
		s.send(
			agentEvent("main", 1, &harnessv1.AgentStarted{Name: "main"}),
			agentEvent("main", 2, &harnessv1.TurnStarted{TurnId: "turn-1", PromptId: promptID}),
			toolA,
			toolA, // resent: counts once
			agentEvent("main", 4, &harnessv1.ToolStarted{ToolCallId: "t2", Name: "Agent"}),
			agentEvent("sub", 1, &harnessv1.AgentStarted{ParentAgentId: "main", ParentToolCallId: "t2", Name: "sub"}),
			agentEvent("sub", 2, &harnessv1.ToolStarted{ToolCallId: "t3", Name: "Grep"}),
			agentEvent("sub", 3, &harnessv1.ToolFinished{ToolCallId: "t3", Status: harnessv1.ToolStatus_ERRORED, Error: "grep blew up"}),
			agentEvent("sub", 4, &harnessv1.Message{Text: "the sub-agent's words, said last"}),
			agentEvent("sub", 5, &harnessv1.AgentFinished{State: harnessv1.AgentState_FAILED, Error: "sub died"}),
			agentEvent("main", 5, &harnessv1.Hook{Name: "PreToolUse", PayloadJson: `{"token":"` + labSecret + `"}`}),
			agentEvent("main", 6, &harnessv1.Message{Text: "an early root message"}),
			agentEvent("main", 7, &harnessv1.Message{Text: "the answer is 42 (" + labSecret + ")"}),
			agentEvent("sub", 6, &harnessv1.Message{Text: "a later sub message"}),
		)
		clock.advance(7 * time.Second)
		s.send(agentEvent("main", 8, &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: promptID, Success: true}))
	}
}

// loadFactor scales the upper bound of every wait for something that should
// happen. Tests run with t.Parallel on a shared, loaded CI node (IMM-2525), and
// a 5s bound that held when tests ran one at a time was missed by two tests
// in one run. A bound only matters when the test would fail, so raising it
// costs a passing run nothing. Waits that assert something does NOT happen
// keep their short windows.
const loadFactor = 6

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(loadFactor * 5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func claude(provider string) LabConfig {
	return LabConfig{Harness: LabHarnessClaude, ProviderID: provider, Model: "claude-test"}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// TestLabCounterFinalAnswer: the final answer is the last message of a root
// agent: a later message of the same root replaces an earlier one, a
// sub-agent's later message does not count, and of two roots the one that
// spoke last wins.
func TestLabCounterFinalAnswer(t *testing.T) {
	t.Parallel()
	c := newLabCounter()
	for _, m := range []*harnessv1.FromHarness{
		agentEvent("a", 1, &harnessv1.AgentStarted{Name: "a"}),
		agentEvent("b", 1, &harnessv1.AgentStarted{Name: "b"}),
		agentEvent("s", 1, &harnessv1.AgentStarted{ParentAgentId: "a"}),
		agentEvent("a", 2, &harnessv1.Message{Text: "a first"}),
		agentEvent("b", 2, &harnessv1.Message{Text: "b first"}),
		agentEvent("a", 3, &harnessv1.Message{Text: "a last"}),
		agentEvent("s", 2, &harnessv1.Message{Text: "sub last"}),
	} {
		c.add(m, labScrubber{})
	}
	if got := c.summary().FinalAnswer; got != "a last" {
		t.Errorf("final answer = %q, want %q", got, "a last")
	}
}

// TestLabScrubberKeepsJSONValid: the scrub replaces the credential however
// JSON escapes it and leaves valid JSON; a short credential is not scrubbed.
func TestLabScrubberKeepsJSONValid(t *testing.T) {
	t.Parallel()
	secret := `ab<c>"d&e\f`
	s := newLabScrubber([]byte(secret))
	for _, enc := range []func(string) []byte{
		func(v string) []byte { b, _ := json.Marshal(map[string]string{"k": "x" + v + "y"}); return b },
		func(v string) []byte {
			var buf bytes.Buffer
			e := json.NewEncoder(&buf)
			e.SetEscapeHTML(false)
			_ = e.Encode(map[string]string{"k": "x" + v + "y"})
			return buf.Bytes()
		},
	} {
		out := s.json(enc(secret))
		var m map[string]string
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatalf("scrubbed JSON %s is invalid: %v", out, err)
		}
		if m["k"] != "x"+labRedacted+"y" {
			t.Errorf("scrubbed value = %q, want the credential redacted", m["k"])
		}
	}
	if got := s.text("say " + secret); got != "say "+labRedacted {
		t.Errorf("text scrub = %q", got)
	}
	if got := newLabScrubber([]byte("short")).text("short"); got != "short" {
		t.Errorf("a short credential was scrubbed: %q", got)
	}
}

// SetPermissionRules keeps the list the run was given (IMM-2907).
func (s *fakeLabSession) SetPermissionRules(_ context.Context, rules []*harnessv1.PermissionRule) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ruleSets = append(s.ruleSets, rules)
	return nil
}

// lastRules is the latest list of rules the run was given as tier:rule text,
// and how many lists it has been given.
func (s *fakeLabSession) lastRules() ([]string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ruleSets) == 0 {
		return nil, 0
	}
	var out []string
	for _, r := range s.ruleSets[len(s.ruleSets)-1] {
		out = append(out, r.GetTier()+":"+ruleText(r.GetToolName(), r.GetRuleContent()))
	}
	slices.Sort(out)
	return out, len(s.ruleSets)
}
