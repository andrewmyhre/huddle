// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

// Package hub is the HarnessHub gRPC server: it starts harnesses through a
// runtime driver, authenticates each one with a per-launch token, keeps the
// agent state tree per launch, and exposes sessions to callers.
//
// The hub owns the protocol; the driver only owns the harness lifecycle.
//
// Events() is a bounded channel (Options.EventBuffer, 256 by default). The
// hub never blocks the stream on a slow consumer and never drops an event
// while the channel is open: when a publish finds the buffer full, the hub
// closes the channel, sets EventsErr to ErrSlowConsumer and logs an error.
// Every event already buffered is still delivered before the close is seen.
// The state tree keeps applying, so View stays correct. When the session
// ends, the channel is closed once its last stream has finished, and
// EventsErr stays nil.
package hub

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/state"
)

const (
	defaultHelloTimeout = 10 * time.Second
	defaultLiveness     = state.DefaultLivenessTimeout
	defaultEventBuffer  = 256
	authHeaderKey       = "authorization"
	launchIDHeaderKey   = "huddle-launch-id"
	// authFailureMessage is the one message for every refused attach, so a
	// caller cannot tell an unknown launch from a wrong token.
	authFailureMessage = "unauthenticated"
	helloRequiredMsg   = "first message must be Hello"
)

var (
	// ErrNotConnected is returned by Prompt and RequestSnapshot when the
	// session has no stream that has sent its Hello.
	ErrNotConnected = errors.New("hub: no connected stream")
	// ErrSlowConsumer is EventsErr after the hub closed Events because the
	// consumer let the buffer fill.
	ErrSlowConsumer = errors.New("hub: event consumer too slow; events channel closed")
	// ErrInvalidDecision is RespondPermission for a decision that names no
	// request.
	ErrInvalidDecision = errors.New("hub: permission decision has no request id")
	// ErrNotPending is RespondPermission (and RespondQuestion, for a
	// question) for a request no agent is holding,
	// one already answered (a stale or duplicate decision), one a LOST agent
	// holds, or any request once the session has ended (IMM-2011): nothing
	// can act on an answer to a dead harness.
	ErrNotPending = errors.New("hub: permission request is not pending")
	// ErrPermissionsUnsupported is RespondPermission to a harness whose Hello
	// did not advertise permission_requests.
	ErrPermissionsUnsupported = errors.New("hub: harness does not take permission decisions")
	// ErrInvalidAnswer is RespondQuestion for an answer that names no
	// question.
	ErrInvalidAnswer = errors.New("hub: question answer has no request id")
	// ErrQuestionsUnsupported is RespondQuestion to a harness whose Hello did
	// not advertise question_requests.
	ErrQuestionsUnsupported = errors.New("hub: harness does not take question answers")

	// ErrInvalidTurn is InterruptTurn for an empty turn id.
	ErrInvalidTurn = errors.New("hub: interrupt has no turn id")
	// ErrInvalidCompact is CompactContext for an empty request id.
	ErrInvalidCompact = errors.New("hub: compact has no request id")
	// ErrInvalidDispatch is RespondDispatch for a result with no request id.
	ErrInvalidDispatch = errors.New("hub: dispatch result has no request id")
	// ErrInvalidMCP is RespondMCPListTools or RespondMCPCallTool for a
	// result with no request id.
	ErrInvalidMCP = errors.New("hub: MCP result has no request id")
	// ErrInvalidSkill is RespondSkillBundle for an answer with no request id.
	ErrInvalidSkill = errors.New("hub: skill bundle has no request id")
	// ErrInvalidLoginCode is SendLoginCode for an empty code.
	ErrInvalidLoginCode = errors.New("hub: login code is empty")

	// errReplaced and errStopped are the cancel causes of a stream.
	errReplaced = errors.New("replaced by a newer stream")
	errStopped  = errors.New("session ended")
)

// Spec is the harness to start; see runtime.Spec.
type Spec = runtime.Spec

// RuntimeDriver starts and stops harnesses; see runtime.RuntimeDriver.
type RuntimeDriver = runtime.RuntimeDriver

// Options configures a Hub.
type Options struct {
	// Driver starts the harnesses. Required.
	Driver RuntimeDriver
	// Addr is passed to the harness to dial back.
	Addr string
	// LivenessTimeout bounds a silent harness before the view reads LOST.
	// Defaults to 10s.
	LivenessTimeout time.Duration
	// HelloTimeout bounds how long a new stream may go without its Hello.
	// Defaults to 10s.
	HelloTimeout time.Duration
	// EventBuffer sizes each session's event channel. Defaults to 256.
	EventBuffer int
	// Logger receives hub diagnostics and apply errors. It never receives
	// tokens, Env values or prompt text.
	Logger *zap.Logger
}

// Hub serves the HarnessHub service.
type Hub struct {
	harnessv1.UnimplementedHarnessHubServer

	driver   runtime.RuntimeDriver
	addr     string
	liveness time.Duration
	helloT   time.Duration
	buffer   int
	log      *zap.Logger

	mu       sync.Mutex
	launches map[string]*launch
}

// launch is one live harness. It is removed from Hub.launches when its
// session ends, so its token stops authenticating.
type launch struct {
	id      string
	token   string
	session *Session
	handle  runtime.Handle // set once the driver has started; guarded by Hub.mu
}

// New builds a Hub from opts.
func New(opts Options) *Hub {
	liveness := opts.LivenessTimeout
	if liveness <= 0 {
		liveness = defaultLiveness
	}
	helloT := opts.HelloTimeout
	if helloT <= 0 {
		helloT = defaultHelloTimeout
	}
	buffer := opts.EventBuffer
	if buffer <= 0 {
		buffer = defaultEventBuffer
	}
	log := opts.Logger
	if log == nil {
		log = zap.NewNop()
	}
	return &Hub{
		driver:   opts.Driver,
		addr:     opts.Addr,
		liveness: liveness,
		helloT:   helloT,
		buffer:   buffer,
		log:      log,
		launches: make(map[string]*launch),
	}
}

// Register serves the HarnessHub service on s.
func (h *Hub) Register(s *grpc.Server) {
	harnessv1.RegisterHarnessHubServer(s, h)
}

// Cleanup removes harnesses a previous run of the hub left behind, if the
// driver can (runtime.Cleaner; the Kubernetes driver deletes its leftover
// pods). Call it once at startup, before the first Launch: it removes every
// harness of the driver, including any this hub has already launched. A
// driver without Cleanup makes it a no-op.
func (h *Hub) Cleanup(ctx context.Context) error {
	c, ok := h.driver.(runtime.Cleaner)
	if !ok {
		return nil
	}
	if err := c.Cleanup(ctx); err != nil {
		return fmt.Errorf("hub: cleanup: %w", err)
	}
	return nil
}

// LiveHarnesses names the harnesses launched for sessionID
// (runtime.Spec.SessionID) that have not terminated, if the driver can list
// them (runtime.HarnessLister; the Kubernetes driver lists its pods). It
// names every one the driver still has, including one whose Stop failed and
// one another process launched. A driver that cannot list them names none.
func (h *Hub) LiveHarnesses(ctx context.Context, sessionID string) ([]string, error) {
	l, ok := h.driver.(runtime.HarnessLister)
	if !ok {
		return nil, nil
	}
	names, err := l.LiveHarnesses(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("hub: list harnesses: %w", err)
	}
	return names, nil
}

// LiveHarnessSessions maps every session with a harness that has not
// terminated to those harnesses, in one call to the driver
// (runtime.SessionHarnessLister), for a bulk delete of sessions
// (IMM-2449). A driver that cannot list them maps none; ok reports whether
// it could, so a caller can fall back to LiveHarnesses per session.
func (h *Hub) LiveHarnessSessions(ctx context.Context) (live map[string][]string, ok bool, err error) {
	l, ok := h.driver.(runtime.SessionHarnessLister)
	if !ok {
		return nil, false, nil
	}
	live, err = l.LiveHarnessSessions(ctx)
	if err != nil {
		return nil, true, fmt.Errorf("hub: list harnesses: %w", err)
	}
	return live, true, nil
}

// Launch starts one harness and returns its session. The token is delivered
// to the harness by the driver and is not exposed here. The launch is
// registered before the driver starts, so a harness that dials back at once
// is not refused. The driver ties the harness to ctx (the local driver kills
// it when ctx is cancelled), so pass a context that lives as long as the
// session, not a request context.
func (h *Hub) Launch(ctx context.Context, spec Spec) (*Session, error) {
	if h.driver == nil {
		return nil, errors.New("hub: no driver configured")
	}
	id := randomToken(16)
	token := randomToken(32)
	s := newSession(h, id, state.New(state.Options{LivenessTimeout: h.liveness}))
	l := &launch{id: id, token: token, session: s}
	h.mu.Lock()
	h.launches[id] = l
	h.mu.Unlock()
	handle, err := h.driver.Start(ctx, id, spec, runtime.DialInfo{Addr: h.addr, Token: token})
	if err != nil {
		s.markDone()
		return nil, fmt.Errorf("hub: start harness: %w", err)
	}
	h.mu.Lock()
	l.handle = handle
	h.mu.Unlock()
	h.log.Info("hub: launch started", zap.String("launch", id), zap.String("kind", spec.HarnessKind))
	go h.watchExit(l, handle)
	return s, nil
}

// lookup resolves a launch id; ok is false when unknown or ended.
func (h *Hub) lookup(id string) (*launch, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	l := h.launches[id]
	return l, l != nil
}

func (h *Hub) forget(id string) {
	h.mu.Lock()
	delete(h.launches, id)
	h.mu.Unlock()
}

// tokenEqual compares two tokens in constant time.
func tokenEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// watchExit ends the session when the harness terminates, on its own or
// after Stop. The tree is not touched: non-terminal agents read LOST once
// liveness lapses, and nothing fakes a STOPPED. A stream still attached gets
// one liveness timeout to deliver what the harness sent before it died.
func (h *Hub) watchExit(l *launch, handle runtime.Handle) {
	err := <-handle.Exited()
	h.log.Info("hub: harness exited",
		zap.String("launch", l.id),
		zap.Bool("clean", err == nil),
		zap.Error(err),
	)
	l.session.setExitErr(err)
	l.session.markDone()
	t := time.NewTimer(h.liveness)
	defer t.Stop()
	select {
	case <-l.session.drained:
	case <-t.C:
		l.session.cancelStream(errStopped)
	}
}

// Session is one running harness: its state tree, its events and its
// control surface.
type Session struct {
	hub *Hub
	id  string
	log *zap.Logger

	// mu guards everything below and the tree, which is not safe for
	// concurrent use. Apply and publish happen in one critical section, so
	// Events order is apply order.
	mu        sync.Mutex
	tree      *state.Tree
	live      *attach // the stream that sent the latest Hello
	streams   int     // Attach handlers running for this session
	helloSeen bool    // some stream has sent a Hello before
	ended     bool
	// rules are the project's always-allow rules last given to
	// SetPermissionRules (IMM-2417), nil until then; rulesCapable is whether
	// the live Hello advertised project_permission_rules.
	rules        *harnessv1.PermissionRules
	rulesCapable bool
	// mcp is the session's MCP servers last given to SetMcpServers
	// (IMM-2773), nil until then; mcpCapable is whether the live Hello
	// advertised live_mcp_servers. mcpMu orders the sends like rulesMu does.
	mcp        *harnessv1.McpServers
	mcpCapable bool
	mcpMu      sync.Mutex
	// ctxDoc is the session context last given to SetSessionContext
	// (IMM-2776), nil until then; ctxCapable is whether the live Hello
	// advertised live_session_context. ctxMu orders the sends like mcpMu.
	ctxDoc     *harnessv1.SessionContext
	ctxCapable bool
	ctxMu      sync.Mutex
	// goal is the goal last given to SetSessionGoal (IMM-3058), nil until
	// then; goalCapable is whether the live Hello advertised session_goal.
	// goalMu orders the sends like ctxMu.
	goal        *harnessv1.SessionGoal
	goalCapable bool
	goalMu      sync.Mutex
	// rulesMu is held while the list is read and sent, by SetPermissionRules
	// and by the handler after Attached, so the newest list is always the
	// last one a harness is sent: a handler that read the list before a
	// change cannot send it after the change's own send (IMM-2417).
	rulesMu sync.Mutex
	// afterRulesRead is a test seam: it runs between the handler reading
	// the list and sending it.
	afterRulesRead func()

	events       chan *harnessv1.FromHarness
	eventsClosed bool
	eventsErr    error
	// exitErr is the harness's exit status as the driver reported it
	// (runtime.Handle.Exited), set before Done closes when the harness
	// exited on its own (IMM-2483); never set once stopping is, so a
	// stopped session reports none.
	exitErr  error
	stopping bool

	done    chan struct{}
	drained chan struct{} // closed once ended and no handler is left
}

func newSession(h *Hub, id string, tree *state.Tree) *Session {
	return &Session{
		hub:     h,
		id:      id,
		log:     h.log,
		tree:    tree,
		events:  make(chan *harnessv1.FromHarness, h.buffer),
		done:    make(chan struct{}),
		drained: make(chan struct{}),
	}
}

// ID is the launch id this session serves.
func (s *Session) ID() string { return s.id }

// View is the state tree as of now; safe for concurrent use.
func (s *Session) View() state.View { return s.viewAt(time.Now()) }

func (s *Session) viewAt(now time.Time) state.View {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tree.Sweep(now)
	v := s.tree.View(now)
	if s.ended {
		// An ended session's harness is gone or going, so none of its
		// held requests can be answered any more (IMM-2011): it offers
		// none.
		dropPermissionRequests(v.Roots)
	}
	return v
}

// dropPermissionRequests clears every node's held requests and questions,
// children included.
func dropPermissionRequests(ns []*state.Node) {
	for _, n := range ns {
		n.PermissionRequests = nil
		n.QuestionRequests = nil
		dropPermissionRequests(n.Children)
	}
}

// Events returns the buffered channel of every FromHarness message, Hello
// included, in the order it was applied. See the package docs for the slow
// consumer policy and when the channel closes.
func (s *Session) Events() <-chan *harnessv1.FromHarness { return s.events }

// EventsErr reports why Events was closed: ErrSlowConsumer after an
// overflow, nil while it is open or after a normal session end.
func (s *Session) EventsErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eventsErr
}

// PromptOption sets an optional field of a Prompt.
type PromptOption func(*harnessv1.Prompt)

// WithOutputSchema asks for a structured reply to the prompt (IMM-2191):
// schema is the JSON Schema the caller has already checked. A nil schema
// leaves the prompt unstructured.
func WithOutputSchema(schema *structpb.Struct) PromptOption {
	return func(p *harnessv1.Prompt) { p.OutputSchema = schema }
}

// WithTemperature sets the prompt's sampling temperature (IMM-2219), which
// the caller has already checked against the provider's range.
func WithTemperature(t float64) PromptOption {
	return func(p *harnessv1.Prompt) { p.Temperature = &t }
}

// WithFresh asks for a turn with none of the session's earlier turns
// (IMM-2221). The caller sends it only to a harness whose Hello advertised
// fresh_turns: an older harness ignores the field.
func WithFresh() PromptOption {
	return func(p *harnessv1.Prompt) { p.Fresh = true }
}

// WithAttachments attaches files to the prompt (IMM-2220), in order: an
// inline one goes to the model as a content block after the text, any
// other is written as a file into the working directory. The caller has
// fetched and checked them; mark inline only a type the harness's Hello
// lists in inline_media_types, and send a file one only to a harness whose
// Hello says attachment_files.
func WithAttachments(atts []*harnessv1.PromptAttachment) PromptOption {
	return func(p *harnessv1.Prompt) { p.Attachments = atts }
}

// Prompt sends a prompt to the harness on the live stream. Only the prompt
// id, the text length, whether it carries an output schema, whether it is
// fresh and how many attachments of how many bytes it carries are logged,
// never the text, the schema or an attachment. A schema is sent whether or not the harness
// advertised structured_output: the caller decides what an unstructured
// answer to it means.
func (s *Session) Prompt(ctx context.Context, promptID, text string, opts ...PromptOption) error {
	st := s.liveStream()
	if st == nil {
		return ErrNotConnected
	}
	// Not before the harness has its Attached and the project's rules.
	select {
	case <-st.ready:
	case <-st.ctx.Done():
		return ErrNotConnected
	case <-ctx.Done():
		return ctx.Err()
	}
	p := &harnessv1.Prompt{PromptId: promptID, Text: text}
	for _, o := range opts {
		o(p)
	}
	s.log.Info("hub: prompt", zap.String("launch", s.id), zap.String("prompt_id", promptID), zap.Int("text_len", len(text)),
		zap.Bool("structured", p.GetOutputSchema() != nil), zap.Bool("fresh", p.GetFresh()),
		zap.Int("attachments", len(p.GetAttachments())), zap.Int("attachment_bytes", attachmentBytes(p.GetAttachments())))
	return st.send(&harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_Prompt{Prompt: p},
	})
}

// RetireAgent removes a finished sub-agent from the state tree now (IMM-2625),
// as the sweep does after state.FinishedAgentTTL; see state.Tree.Retire for
// what it refuses.
func (s *Session) RetireAgent(agentID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tree.Retire(agentID)
}

// InterruptTurn asks the harness to cut the turn turnID short (IMM-2026). It
// is fire and forget: the harness ignores it when that turn is not the one
// running, and the turn's outcome arrives as a TurnCompleted with failure
// TURN_FAILURE_TURN_INTERRUPTED. The caller sends it only to a harness
// whose Hello advertised interrupt_turn, since an older one would ignore
// it and the turn would run on.
func (s *Session) InterruptTurn(ctx context.Context, turnID string) error {
	return s.interruptTurn(turnID, false)
}

// InterruptTurnDetaching is InterruptTurn for a person's new message
// overtaking the turn (send now, IMM-3096): the harness keeps the turn's
// pending sub-agents running as background children instead of cancelling
// them (InterruptTurn.detach_children). InterruptTurn is the cancel.
func (s *Session) InterruptTurnDetaching(ctx context.Context, turnID string) error {
	return s.interruptTurn(turnID, true)
}

func (s *Session) interruptTurn(turnID string, detach bool) error {
	if turnID == "" {
		return ErrInvalidTurn
	}
	st := s.liveStream()
	if st == nil {
		return ErrNotConnected
	}
	s.log.Info("hub: interrupt turn", zap.String("launch", s.id), zap.String("turn_id", turnID), zap.Bool("detach_children", detach))
	return st.send(&harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_InterruptTurn{InterruptTurn: &harnessv1.InterruptTurn{TurnId: turnID, DetachChildren: detach}},
	})
}

// CompactContext asks the harness to compact the agent's context now
// (IMM-2455). It is fire and forget: the harness answers with Compaction
// events carrying requestID, ending with exactly one FINISHED (with an error
// when it failed or refused). The caller sends it only to a harness whose
// Hello advertised compact_context, since an older one would ignore it and
// never answer.
func (s *Session) CompactContext(ctx context.Context, requestID string) error {
	if requestID == "" {
		return ErrInvalidCompact
	}
	st := s.liveStream()
	if st == nil {
		return ErrNotConnected
	}
	s.log.Info("hub: compact context", zap.String("launch", s.id), zap.String("request_id", requestID))
	return st.send(&harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_CompactContext{CompactContext: &harnessv1.CompactContext{RequestId: requestID}},
	})
}

// RespondDispatch answers a DispatchRequested (IMM-2653) with the child's
// result. The request is the harness's own pending tool call, so the hub
// keeps no record of it: it only forwards the answer on the live stream, and
// refuses one with no request id (ErrInvalidDispatch) or no stream
// (ErrNotConnected). Only the request id and whether it is an error are
// logged, never the reply text.
func (s *Session) RespondDispatch(ctx context.Context, result *harnessv1.DispatchResult) error {
	if result == nil || result.GetRequestId() == "" {
		return ErrInvalidDispatch
	}
	st := s.liveStream()
	if st == nil {
		return ErrNotConnected
	}
	s.log.Info("hub: dispatch result", zap.String("launch", s.id),
		zap.String("request_id", result.GetRequestId()), zap.Bool("error", result.GetError() != ""))
	return st.send(&harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_DispatchResult{DispatchResult: result},
	})
}

// RespondAgents answers a ListAgentsRequested, ReadAgentRequested or
// StopAgentRequested (IMM-3097) with res. Like RespondDispatch it only
// forwards to the live stream, and refuses an answer with no request id
// (ErrInvalidDispatch) or no stream (ErrNotConnected). The agents' text is
// never logged.
func (s *Session) RespondAgents(ctx context.Context, res *harnessv1.AgentsResult) error {
	if res == nil || res.GetRequestId() == "" {
		return ErrInvalidDispatch
	}
	st := s.liveStream()
	if st == nil {
		return ErrNotConnected
	}
	s.log.Info("hub: agents result", zap.String("launch", s.id),
		zap.String("request_id", res.GetRequestId()), zap.Bool("error", res.GetError() != ""))
	return st.send(&harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_AgentsResult{AgentsResult: res},
	})
}

// RespondMCPListTools answers an McpListTools (IMM-2675). Like
// RespondDispatch it only forwards to the live stream: the request is the
// harness's own pending tool call. Only the request id and whether it is an
// error are logged, never the tools or the error text.
func (s *Session) RespondMCPListTools(ctx context.Context, result *harnessv1.McpListToolsResult) error {
	if result == nil || result.GetRequestId() == "" {
		return ErrInvalidMCP
	}
	st := s.liveStream()
	if st == nil {
		return ErrNotConnected
	}
	s.log.Info("hub: mcp list tools result", zap.String("launch", s.id),
		zap.String("request_id", result.GetRequestId()), zap.Bool("error", result.GetError() != ""))
	return st.send(&harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_McpListToolsResult{McpListToolsResult: result},
	})
}

// RespondMCPCallTool answers an McpCallTool (IMM-2675); see
// RespondMCPListTools. The result's content is never logged.
func (s *Session) RespondMCPCallTool(ctx context.Context, result *harnessv1.McpCallToolResult) error {
	if result == nil || result.GetRequestId() == "" {
		return ErrInvalidMCP
	}
	st := s.liveStream()
	if st == nil {
		return ErrNotConnected
	}
	s.log.Info("hub: mcp call tool result", zap.String("launch", s.id),
		zap.String("request_id", result.GetRequestId()), zap.Bool("error", result.GetError() != ""),
		zap.Bool("is_error", result.GetIsError()))
	return st.send(&harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_McpCallToolResult{McpCallToolResult: result},
	})
}

// RespondSkillBundle answers a SkillFetch (IMM-2878); see RespondMCPListTools.
// Only the request id, the skill id and whether it is an error are logged,
// never the bundle.
func (s *Session) RespondSkillBundle(ctx context.Context, result *harnessv1.SkillBundle) error {
	if result == nil || result.GetRequestId() == "" {
		return ErrInvalidSkill
	}
	st := s.liveStream()
	if st == nil {
		return ErrNotConnected
	}
	s.log.Info("hub: skill bundle", zap.String("launch", s.id),
		zap.String("request_id", result.GetRequestId()), zap.String("skill_id", result.GetSkillId()),
		zap.Bool("error", result.GetError() != ""))
	return st.send(&harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_SkillBundle{SkillBundle: result},
	})
}

// SendLoginCode relays the code#state a user pasted to a claude-login
// launch (IMM-2961), which writes it to its CLI's stdin. The code is a
// one-time credential: nothing here logs it, not even its length.
func (s *Session) SendLoginCode(ctx context.Context, code string) error {
	if code == "" {
		return ErrInvalidLoginCode
	}
	st := s.liveStream()
	if st == nil {
		return ErrNotConnected
	}
	s.log.Info("hub: login code relayed", zap.String("launch", s.id))
	return st.send(&harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_LoginCode{LoginCode: &harnessv1.LoginCode{Code: code}},
	})
}

// SetPermissionRules makes rules the project's whole always-allow list for
// this session (IMM-2417). It is kept, and sent to a harness whose Hello
// advertised project_permission_rules right after every Attached, and at
// once to the live stream, so a rule deleted mid-session stops matching as
// soon as the harness reads it. A harness without the capability is sent
// nothing and keeps asking, and a session with no live stream sends it when
// one attaches. It replaces the list, so an empty rules clears it.
func (s *Session) SetPermissionRules(ctx context.Context, rules []*harnessv1.PermissionRule) error {
	s.rulesMu.Lock()
	defer s.rulesMu.Unlock()
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return ErrNotConnected
	}
	s.rules = &harnessv1.PermissionRules{Rules: rules}
	st, capable := s.live, s.rulesCapable
	s.mu.Unlock()
	if st == nil || !capable {
		return nil
	}
	return st.send(permissionRulesMsg(rules))
}

// ProjectPermissionRulesSupported reports whether the live harness's Hello
// advertised project_permission_rules: false before any Hello.
func (s *Session) ProjectPermissionRulesSupported() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live != nil && s.rulesCapable
}

// sendRulesAfterAttached sends st the list set so far, if it should get
// one. The list is read and sent under rulesMu, so a SetPermissionRules that
// lands in between waits and sends its newer list after this one.
func (s *Session) sendRulesAfterAttached(st *attach) error {
	s.rulesMu.Lock()
	defer s.rulesMu.Unlock()
	msg := s.rulesFor(st)
	if msg == nil {
		return nil
	}
	if s.afterRulesRead != nil {
		s.afterRulesRead()
	}
	return st.send(msg)
}

// rulesFor is the PermissionRules message to send st after its Attached, or
// nil when there is none to send: no list was set, or st is not the live
// stream or its harness cannot take one.
func (s *Session) rulesFor(st *attach) *harnessv1.ToHarness {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live != st || !s.rulesCapable || s.rules == nil {
		return nil
	}
	return permissionRulesMsg(s.rules.GetRules())
}

func permissionRulesMsg(rules []*harnessv1.PermissionRule) *harnessv1.ToHarness {
	return &harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_PermissionRules{PermissionRules: &harnessv1.PermissionRules{Rules: rules}},
	}
}

// SetMcpServers makes servers the session's whole MCP server list (IMM-2773).
// It is kept, and sent to a harness whose Hello advertised live_mcp_servers
// right after every Attached, and at once to the live stream. A harness
// without the capability is sent nothing and keeps its launch set; a session
// with no live stream sends it when one attaches. It replaces the list, so
// an empty list removes every server.
func (s *Session) SetMcpServers(ctx context.Context, servers []*harnessv1.McpServer) error {
	s.mcpMu.Lock()
	defer s.mcpMu.Unlock()
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return ErrNotConnected
	}
	s.mcp = &harnessv1.McpServers{Servers: servers}
	st, capable := s.live, s.mcpCapable
	s.mu.Unlock()
	if st == nil || !capable {
		return nil
	}
	return st.send(mcpServersMsg(servers))
}

// LiveMcpServersSupported reports whether the live harness's Hello advertised
// live_mcp_servers: false before any Hello.
func (s *Session) LiveMcpServersSupported() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live != nil && s.mcpCapable
}

// sendMcpServersAfterAttached sends st the list set so far, if it should get
// one, under mcpMu so a SetMcpServers that lands in between sends its newer
// list after this one.
func (s *Session) sendMcpServersAfterAttached(st *attach) error {
	s.mcpMu.Lock()
	defer s.mcpMu.Unlock()
	s.mu.Lock()
	if s.live != st || !s.mcpCapable || s.mcp == nil {
		s.mu.Unlock()
		return nil
	}
	msg := mcpServersMsg(s.mcp.GetServers())
	s.mu.Unlock()
	return st.send(msg)
}

func mcpServersMsg(servers []*harnessv1.McpServer) *harnessv1.ToHarness {
	return &harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_McpServers{McpServers: &harnessv1.McpServers{Servers: servers}},
	}
}

// NetworkUpdatesLive reports whether the driver can change a launch's
// network policy in place: it implements runtime.PolicyUpdater and, if it can
// say (runtime.PolicyUpdatesChecker), found at startup that it may (IMM-2771).
func (s *Session) NetworkUpdatesLive() bool {
	u, ok := s.hub.driver.(runtime.PolicyUpdater)
	if !ok {
		return false
	}
	if c, ok := u.(runtime.PolicyUpdatesChecker); ok {
		return c.PolicyUpdatesEnabled()
	}
	return true
}

// UpdateNetwork gives the launch's network policy the rules spec carries
// (IMM-2771), through the driver, which checks them as a launch's are. A
// driver that cannot change a policy in place answers
// runtime.ErrPolicyUpdatesUnavailable without trying. An ended session
// answers ErrNotConnected.
func (s *Session) UpdateNetwork(ctx context.Context, spec runtime.Spec) error {
	s.mu.Lock()
	ended := s.ended
	s.mu.Unlock()
	if ended {
		return ErrNotConnected
	}
	if !s.NetworkUpdatesLive() {
		return runtime.ErrPolicyUpdatesUnavailable
	}
	return s.hub.driver.(runtime.PolicyUpdater).UpdatePolicy(ctx, s.id, spec)
}

// MaxSessionContextBytes is the largest session.md SetSessionContext takes
// (IMM-2776). The file is a few lines of names; this is room for a project
// with very many servers and rules, and a bound on what a push can write to
// the pod's /tmp.
const MaxSessionContextBytes = 64 << 10

// ErrSessionContextTooLarge is SetSessionContext's refusal of a document over
// MaxSessionContextBytes. The previous document stays.
var ErrSessionContextTooLarge = errors.New("hub: session context is over the size limit")

// SetSessionContext makes markdown the session's session.md (IMM-2776). It is
// kept, and sent to a harness whose Hello advertised live_session_context
// right after every Attached, and at once to the live stream. A harness
// without the capability is sent nothing and keeps the file it wrote at
// launch; a session with no live stream sends it when one attaches. It
// replaces the document, and is refused, with the previous one kept, when it
// is over MaxSessionContextBytes.
func (s *Session) SetSessionContext(ctx context.Context, markdown string) error {
	if len(markdown) > MaxSessionContextBytes {
		return ErrSessionContextTooLarge
	}
	s.ctxMu.Lock()
	defer s.ctxMu.Unlock()
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return ErrNotConnected
	}
	s.ctxDoc = &harnessv1.SessionContext{Markdown: markdown}
	st, capable := s.live, s.ctxCapable
	s.mu.Unlock()
	if st == nil || !capable {
		return nil
	}
	return st.send(sessionContextMsg(markdown))
}

// LiveSessionContextSupported reports whether the live harness's Hello
// advertised live_session_context: false before any Hello.
func (s *Session) LiveSessionContextSupported() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live != nil && s.ctxCapable
}

// sendSessionContextAfterAttached sends st the document set so far, if it
// should get one, under ctxMu so a SetSessionContext that lands in between
// sends its newer document after this one.
func (s *Session) sendSessionContextAfterAttached(st *attach) error {
	s.ctxMu.Lock()
	defer s.ctxMu.Unlock()
	s.mu.Lock()
	if s.live != st || !s.ctxCapable || s.ctxDoc == nil {
		s.mu.Unlock()
		return nil
	}
	msg := sessionContextMsg(s.ctxDoc.GetMarkdown())
	s.mu.Unlock()
	return st.send(msg)
}

func sessionContextMsg(markdown string) *harnessv1.ToHarness {
	return &harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_SessionContext{SessionContext: &harnessv1.SessionContext{Markdown: markdown}},
	}
}

// SetSessionGoal makes goal the session's goal (IMM-3058). It is kept, and
// sent to a harness whose Hello advertised session_goal right after every
// Attached, and at once to the live stream. A harness without the capability
// is sent nothing; a session with no live stream sends it when one attaches.
// A cleared goal (goal.Cleared) is kept and sent too, so a harness that held
// an earlier goal stops enforcing it.
func (s *Session) SetSessionGoal(ctx context.Context, goal *harnessv1.SessionGoal) error {
	if goal == nil {
		return errors.New("hub: nil session goal")
	}
	s.goalMu.Lock()
	defer s.goalMu.Unlock()
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return ErrNotConnected
	}
	s.goal = goal
	st, capable := s.live, s.goalCapable
	s.mu.Unlock()
	if st == nil || !capable {
		return nil
	}
	return st.send(sessionGoalMsg(goal))
}

// SessionGoalSupported reports whether the live harness's Hello advertised
// session_goal: false before any Hello.
func (s *Session) SessionGoalSupported() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live != nil && s.goalCapable
}

// SessionGoalUnsupported reports whether a live harness's Hello said it does
// not hold the agent to a goal (no session_goal, an image older than IMM-3058):
// such a harness has no goal_report tool. False when there is no live stream
// yet, because nothing is known then (IMM-3075).
func (s *Session) SessionGoalUnsupported() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live != nil && !s.goalCapable
}

// sendGoalAfterAttached sends st the goal set so far, if it should get one,
// under goalMu so a SetSessionGoal that lands in between sends its newer goal
// after this one.
func (s *Session) sendGoalAfterAttached(st *attach) error {
	s.goalMu.Lock()
	defer s.goalMu.Unlock()
	s.mu.Lock()
	if s.live != st || !s.goalCapable || s.goal == nil {
		s.mu.Unlock()
		return nil
	}
	msg := sessionGoalMsg(s.goal)
	s.mu.Unlock()
	return st.send(msg)
}

func sessionGoalMsg(g *harnessv1.SessionGoal) *harnessv1.ToHarness {
	return &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_SessionGoal{SessionGoal: proto.Clone(g).(*harnessv1.SessionGoal)}}
}

// RequestSnapshot asks the harness for a fresh snapshot under requestID,
// which the Snapshot on Events echoes.
func (s *Session) RequestSnapshot(ctx context.Context, requestID string) error {
	st := s.liveStream()
	if st == nil {
		return ErrNotConnected
	}
	return st.send(snapshotRequest(requestID))
}

// RespondPermission answers a PermissionRequested (IMM-2063): it forwards the
// decision to the harness, which resumes the held call, and records the
// answer in the tree. It refuses, sending nothing, a harness that did not
// advertise permission_requests (ErrPermissionsUnsupported) and a request
// the tree does not hold or that is already answered (ErrNotPending), so a
// stale or duplicate answer is reported rather than taken for success. A
// request held by a LOST agent, or any request once the session has ended,
// is not pending either (IMM-2011).
//
// The answer is recorded before the send, so a concurrent duplicate is
// refused, and dropped again when the send fails, so the request stays
// answerable. A send that returned nil on a stream that was then replaced
// can still lose the decision; the harness's resync snapshot then lists the
// request again, unanswered, and it can be answered again. The request stays
// in the view until the harness's PermissionResolved closes it.
func (s *Session) RespondPermission(ctx context.Context, decision *harnessv1.PermissionDecision) error {
	if decision == nil || decision.GetRequestId() == "" {
		return ErrInvalidDecision
	}
	id := decision.GetRequestId()
	s.mu.Lock()
	st := s.live
	switch {
	case s.ended:
		s.mu.Unlock()
		return ErrNotPending
	case st == nil:
		s.mu.Unlock()
		return ErrNotConnected
	case !s.tree.PermissionRequestsSupported():
		s.mu.Unlock()
		return ErrPermissionsUnsupported
	}
	answered := s.tree.AnswerPermission(id, state.PermissionAnswer{
		AnsweredBy: decision.GetAnsweredBy(),
		Answerer:   decision.GetAnswerer(),
		Allow:      decision.GetAllow(),
		At:         time.Now(),
	})
	s.mu.Unlock()
	if !answered {
		return ErrNotPending
	}
	s.log.Info("hub: permission decision",
		zap.String("launch", s.id),
		zap.String("request_id", id),
		zap.Bool("allow", decision.GetAllow()),
		zap.String("answered_by", decision.GetAnsweredBy().String()),
	)
	err := st.send(&harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_PermissionDecision{PermissionDecision: decision},
	})
	if err != nil {
		s.mu.Lock()
		s.tree.UnanswerPermission(id)
		s.mu.Unlock()
	}
	return err
}

// RespondQuestion answers a QuestionAsked (IMM-2015): it forwards the answer
// to the harness, which gives it to the agent, and records it in the tree.
// It makes the guarantees RespondPermission makes, by the same means: it
// refuses, sending nothing, a harness that did not advertise
// question_requests (ErrQuestionsUnsupported) and a question the tree does
// not hold, already answered, held by a LOST agent or by an ended session
// (ErrNotPending), so of two answers racing for one question exactly one is
// sent; and it drops its record again when the send fails, so the question
// stays answerable. The question stays in the view until the harness's
// QuestionAnswered closes it. Only the request id and reply count are
// logged, never the answer text.
func (s *Session) RespondQuestion(ctx context.Context, answer *harnessv1.QuestionAnswer) error {
	if answer == nil || answer.GetRequestId() == "" {
		return ErrInvalidAnswer
	}
	id := answer.GetRequestId()
	s.mu.Lock()
	st := s.live
	switch {
	case s.ended:
		s.mu.Unlock()
		return ErrNotPending
	case st == nil:
		s.mu.Unlock()
		return ErrNotConnected
	case !s.tree.QuestionRequestsSupported():
		s.mu.Unlock()
		return ErrQuestionsUnsupported
	}
	answered := s.tree.AnswerQuestion(id, state.QuestionAnswerAudit{
		AnsweredBy: answer.GetAnsweredBy(),
		Answerer:   answer.GetAnswerer(),
		At:         time.Now(),
	})
	s.mu.Unlock()
	if !answered {
		return ErrNotPending
	}
	s.log.Info("hub: question answer",
		zap.String("launch", s.id),
		zap.String("request_id", id),
		zap.Int("replies", len(answer.GetReplies())),
		zap.String("answered_by", answer.GetAnsweredBy().String()),
	)
	err := st.send(&harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_QuestionAnswer{QuestionAnswer: answer},
	})
	if err != nil {
		s.mu.Lock()
		s.tree.UnanswerQuestion(id)
		s.mu.Unlock()
	}
	return err
}

// Stop terminates the harness through its driver, ends the session and
// closes its stream. It is idempotent.
//
// The drivers stop gracefully (the local driver sends SIGTERM, the
// Kubernetes driver deletes the pod with a grace period), so a harness may
// still be sending its last events, such as AgentFinished{STOPPED}, when
// the driver reports it gone. Stop therefore ends the session the way an
// exit does (watchExit): the attached stream is still applied until it
// ends on its own, for up to one liveness timeout or until ctx ends, and
// only then is it closed.
func (s *Session) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	var handle runtime.Handle
	s.hub.mu.Lock()
	if l := s.hub.launches[s.id]; l != nil {
		handle = l.handle
	}
	s.hub.mu.Unlock()
	var err error
	if handle != nil {
		err = handle.Stop(ctx)
	}
	s.markDone()
	t := time.NewTimer(s.hub.liveness)
	defer t.Stop()
	select {
	case <-s.drained:
	case <-t.C:
	case <-ctx.Done():
	}
	s.cancelStream(errStopped)
	return err
}

// Done closes when the session ends: Stop or the harness exiting.
func (s *Session) Done() <-chan struct{} { return s.done }

// ExitErr is the harness's exit status as its driver reported it, such as
// a kube pod that did not start in time because its image would not pull
// (IMM-2483). It is set before Done closes when the harness exited on its
// own, and is nil while it runs, after a clean exit, and for good once Stop
// has been called, whatever the driver reports after (its exit status is
// then the stop's, such as kube.ErrStopped, not a failure).
func (s *Session) ExitErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exitErr
}

// setExitErr records err unless Stop has been called or the session has
// already ended.
func (s *Session) setExitErr(err error) {
	s.mu.Lock()
	if !s.stopping && !s.ended {
		s.exitErr = err
	}
	s.mu.Unlock()
}

// markDone ends the session exactly once: Done closes, the launch stops
// authenticating, and Events closes as soon as no handler is left.
func (s *Session) markDone() {
	s.hub.forget(s.id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.ended = true
	close(s.done)
	if s.streams == 0 {
		s.finishLocked()
	}
}

// finishLocked closes Events (unless an overflow already did) and drained.
// It runs once: when the session has ended and its last handler left.
func (s *Session) finishLocked() {
	s.closeEventsLocked(nil)
	close(s.drained)
}

// closeEventsLocked closes Events once. s.mu must be held.
func (s *Session) closeEventsLocked(cause error) {
	if s.eventsClosed {
		return
	}
	s.eventsClosed = true
	s.eventsErr = cause
	close(s.events)
}

func (s *Session) liveStream() *attach {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live
}

func (s *Session) cancelStream(cause error) {
	if st := s.liveStream(); st != nil {
		st.cancel(cause)
	}
}

// join counts a new handler; it fails once the session has ended.
func (s *Session) join() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return false
	}
	s.streams++
	return true
}

// leave uncounts a handler and clears the live slot if it was this stream.
func (s *Session) leave(st *attach) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.streams--
	if s.live == st {
		s.live = nil
	}
	if s.ended && s.streams == 0 {
		s.finishLocked()
	}
}

// hello applies and publishes st's Hello and makes st the live stream,
// closing the one it replaces. resync is true when an earlier stream had
// already sent a Hello, so the harness must resend its tree; that holds
// whether or not the earlier stream is still attached. applied is the last
// seq the tree has applied per agent id, read under the same lock that makes
// st live, for the Attached acknowledgement.
func (s *Session) hello(st *attach, m *harnessv1.FromHarness, now time.Time) (applied map[string]uint64, resync, ok bool) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return nil, false, false
	}
	old := s.live
	s.live = st
	s.rulesCapable = m.GetHello().GetCapabilities().GetProjectPermissionRules()
	s.mcpCapable = m.GetHello().GetCapabilities().GetLiveMcpServers()
	s.ctxCapable = m.GetHello().GetCapabilities().GetLiveSessionContext()
	s.goalCapable = m.GetHello().GetCapabilities().GetSessionGoal()
	resync = s.helloSeen
	s.helloSeen = true
	s.applyLocked(m, now)
	s.publishLocked(m)
	applied = s.tree.AppliedSeqs()
	s.mu.Unlock()
	if old != nil && old != st {
		old.cancel(errReplaced)
	}
	return applied, resync, true
}

// receive applies and publishes one message of st, unless st has been
// replaced; it reports false when st is no longer live.
func (s *Session) receive(st *attach, m *harnessv1.FromHarness, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live != st {
		return false
	}
	s.applyLocked(m, now)
	s.publishLocked(m)
	return true
}

// publishLocked delivers m to Events, or closes Events when the buffer is
// full. s.mu must be held.
func (s *Session) publishLocked(m *harnessv1.FromHarness) {
	if s.eventsClosed {
		return
	}
	select {
	case s.events <- m:
		return
	default:
	}
	s.closeEventsLocked(ErrSlowConsumer)
	s.log.Error("hub: event channel full; consumer disconnected",
		zap.String("launch", s.id),
		zap.Int("buffer", cap(s.events)),
	)
}

// applyLocked folds one message into the tree, logging (never returning)
// any error the state machine reports. s.mu must be held.
func (s *Session) applyLocked(m *harnessv1.FromHarness, now time.Time) {
	var err error
	switch {
	case m.GetHello() != nil:
		s.tree.Hello(m.GetHello(), now)
	case m.GetAgentEvent() != nil:
		err = s.tree.Apply(m.GetAgentEvent(), now)
	case m.GetSnapshot() != nil:
		err = s.tree.ApplySnapshot(m.GetSnapshot(), now)
	default:
		// A Heartbeat, or a message kind this hub does not know: either
		// way the harness is alive.
		s.tree.Heartbeat(now)
	}
	s.tree.Sweep(now)
	if err != nil {
		s.log.Warn("hub: apply failed",
			zap.String("launch", s.id),
			zap.String("agent_id", m.GetAgentEvent().GetAgentId()),
			zap.Uint64("seq", m.GetAgentEvent().GetSeq()),
			zap.String("request_id", m.GetSnapshot().GetRequestId()),
			zap.Error(err),
		)
	}
}

// Attach serves one bidirectional stream of a launch. The first message
// must be a Hello within the hello timeout. A stream becomes live with its
// Hello and replaces (closes, with Aborted) the previous live stream. The
// hub then sends an Attached acknowledgement with the last applied seq per
// agent, so the harness can drop events it already has and resend only the
// gap; when a stream had sent a Hello before, it sends a SnapshotRequest
// too, so the harness resyncs.
func (h *Hub) Attach(stream grpc.BidiStreamingServer[harnessv1.FromHarness, harnessv1.ToHarness]) error {
	ctx := stream.Context()
	id, token := authFromContext(ctx)
	l, ok := h.lookup(id)
	// Compare even when the launch is unknown to keep timing uniform.
	expected := token
	if ok {
		expected = l.token
	}
	if !tokenEqual(expected, token) || !ok || token == "" {
		h.log.Warn("hub: attach refused", zap.Int("launch_id_len", len(id)), zap.Bool("token_present", token != ""))
		return status.Error(codes.Unauthenticated, authFailureMessage)
	}
	s := l.session
	if !s.join() {
		// The session ended between the lookup and now.
		return status.Error(codes.Unauthenticated, authFailureMessage)
	}
	st := newAttach(stream)
	defer s.leave(st)
	defer st.close()

	recv := st.startRecv()
	hello := time.NewTimer(h.helloT)
	defer hello.Stop()

	var first *harnessv1.FromHarness
	select {
	case r := <-recv:
		if r.err != nil {
			return endStatus(r.err)
		}
		first = r.m
	case <-hello.C:
		h.log.Warn("hub: no Hello within the deadline", zap.String("launch", s.id))
		return status.Error(codes.InvalidArgument, helloRequiredMsg)
	case <-st.ctx.Done():
		return causeStatus(st.ctx)
	}
	if first.GetHello() == nil {
		h.log.Warn("hub: first message is not Hello", zap.String("launch", s.id))
		return status.Error(codes.InvalidArgument, helloRequiredMsg)
	}
	applied, resync, live := s.hello(st, first, time.Now())
	if !live {
		return status.Error(codes.Unavailable, errStopped.Error())
	}
	h.log.Info("hub: stream live", zap.String("launch", s.id), zap.Bool("resync", resync))
	if err := st.send(attached(applied)); err != nil {
		return causeStatus(st.ctx)
	}
	// The project's rules go right after Attached, so a relaunch or a
	// reconnect starts with the current list (IMM-2417).
	if err := s.sendRulesAfterAttached(st); err != nil {
		return causeStatus(st.ctx)
	}
	// The session's MCP servers go right after the rules (IMM-2773).
	if err := s.sendMcpServersAfterAttached(st); err != nil {
		return causeStatus(st.ctx)
	}
	// Then the session context, so a relaunch or a reconnect has the current
	// file (IMM-2776).
	if err := s.sendSessionContextAfterAttached(st); err != nil {
		return causeStatus(st.ctx)
	}
	// And the session's goal, so a relaunch or a reconnect enforces the
	// current one (IMM-3058).
	if err := s.sendGoalAfterAttached(st); err != nil {
		return causeStatus(st.ctx)
	}
	if resync {
		reqID := randomToken(8)
		h.log.Info("hub: resync snapshot requested", zap.String("launch", s.id), zap.String("request_id", reqID))
		if err := st.send(snapshotRequest(reqID)); err != nil {
			return causeStatus(st.ctx)
		}
	}
	st.markReady()

	for {
		select {
		case r := <-recv:
			if r.err != nil {
				h.log.Info("hub: stream ended", zap.String("launch", s.id), zap.Error(r.err))
				return endStatus(r.err)
			}
			if !s.receive(st, r.m, time.Now()) {
				return status.Error(codes.Aborted, errReplaced.Error())
			}
		case <-st.ctx.Done():
			return causeStatus(st.ctx)
		}
	}
}

func snapshotRequest(id string) *harnessv1.ToHarness {
	return &harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_SnapshotRequest{SnapshotRequest: &harnessv1.SnapshotRequest{RequestId: id}},
	}
}

func attached(applied map[string]uint64) *harnessv1.ToHarness {
	return &harnessv1.ToHarness{
		Msg: &harnessv1.ToHarness_Attached{Attached: &harnessv1.Attached{AppliedSeq: applied, AgentControl: true}},
	}
}

// attach is one stream of a session. Its ctx is cancelled, with a cause,
// when a newer stream replaces it or the session ends; that ends the
// handler, which closes the gRPC stream.
type attach struct {
	stream grpc.BidiStreamingServer[harnessv1.FromHarness, harnessv1.ToHarness]
	ctx    context.Context
	cancel context.CancelCauseFunc
	quit   chan struct{}
	// sendMu serializes Send: gRPC allows one SendMsg alongside one
	// RecvMsg, not two SendMsg at once.
	sendMu sync.Mutex
	closed atomic.Bool
	// ready is closed once the handler has sent Attached and the project's
	// rules, so a prompt cannot reach the harness before the rules that
	// decide its first tool call (IMM-2417). It is closed when the handler
	// returns too, so nothing waits on a dead stream.
	ready     chan struct{}
	readyOnce sync.Once
}

func (a *attach) markReady() { a.readyOnce.Do(func() { close(a.ready) }) }

type recvResult struct {
	m   *harnessv1.FromHarness
	err error
}

func newAttach(stream grpc.BidiStreamingServer[harnessv1.FromHarness, harnessv1.ToHarness]) *attach {
	ctx, cancel := context.WithCancelCause(stream.Context())
	return &attach{stream: stream, ctx: ctx, cancel: cancel, quit: make(chan struct{}), ready: make(chan struct{})}
}

// startRecv runs the one receiver of the stream. It exits on the first
// Recv error, which gRPC delivers at the latest once the handler returns,
// and never blocks after the handler has quit.
func (a *attach) startRecv() <-chan recvResult {
	ch := make(chan recvResult)
	go func() {
		for {
			m, err := a.stream.Recv()
			select {
			case ch <- recvResult{m, err}:
			case <-a.quit:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return ch
}

// close marks the stream finished; called once as the handler returns.
func (a *attach) close() {
	a.markReady()
	a.closed.Store(true)
	a.cancel(errStopped)
	close(a.quit)
}

// send sends one message to the harness, serialized per stream. It refuses
// once the stream is replaced or finished.
func (a *attach) send(m *harnessv1.ToHarness) error {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	if a.closed.Load() || a.ctx.Err() != nil {
		return ErrNotConnected
	}
	return a.stream.Send(m)
}

// causeStatus maps a cancelled stream ctx to the status its handler returns.
func causeStatus(ctx context.Context) error {
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, errReplaced):
		return status.Error(codes.Aborted, errReplaced.Error())
	case errors.Is(cause, errStopped):
		return status.Error(codes.Unavailable, errStopped.Error())
	default:
		return status.FromContextError(ctx.Err()).Err()
	}
}

// endStatus maps a Recv error to the handler's return value. A clean end of
// stream from the harness is not an error.
func endStatus(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	return status.Error(codes.Unknown, "stream error")
}

// authFromContext extracts the launch id and bearer token from the stream
// metadata.
func authFromContext(ctx context.Context) (launchID, token string) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return "", ""
	}
	if vals := md.Get(launchIDHeaderKey); len(vals) > 0 {
		launchID = vals[0]
	}
	if vals := md.Get(authHeaderKey); len(vals) > 0 {
		v := strings.TrimSpace(vals[0])
		if len(v) > 7 && strings.EqualFold(v[:7], "Bearer ") {
			token = strings.TrimSpace(v[7:])
		}
	}
	return launchID, token
}

// randomToken returns a base64url (no padding) string of n random bytes.
func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // a weak token must never be issued
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// attachmentBytes is the total size of atts' data.
func attachmentBytes(atts []*harnessv1.PromptAttachment) int {
	n := 0
	for _, i := range atts {
		n += len(i.GetData())
	}
	return n
}
