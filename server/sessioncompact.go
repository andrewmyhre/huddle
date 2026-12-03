package server

import (
	"context"
	"errors"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"go.uber.org/zap"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Context fill and compaction on request (IMM-2455).
//
// Context fill: a harness that says Capabilities.context_usage_events sends
// ContextUsage after each root turn and each compaction. It is stored like
// every event (kind context_usage, on the event stream), and the latest one
// is the session read's context: the run's in memory while it is in
// flight here, else the newest stored one, so a resumed or ended
// session still shows its last reading.
//
// Compaction: POST .../compact sends the harness CompactContext, only while
// the session is idle here (no turn open, nothing queued, no send now
// or cancel cutting a turn). The harness answers with Compaction events
// that carry the request id, ending with exactly one FINISHED (with error
// when it failed or refused). Until that FINISHED the run sends the harness
// no message: one accepted meanwhile waits, as behind a send now's cut, and
// goes once the compaction is over. Not queued itself: a compaction asked
// for while a turn runs is refused with 409, because the harness can only
// compact between turns, and a compaction waiting behind queued messages
// would need its own place in the stored queue to survive a resume, which a
// caller could not see or cancel. A caller retries once the session is
// idle.
var (
	// errCompactUnsupported: the harness's Hello did not advertise
	// compact_context (or its session cannot send one); an older harness
	// would ignore the request and never answer.
	errCompactUnsupported = errors.New("the conversation's harness does not support compacting on request (its Hello did not advertise compact_context)")
	// errCompactBusy: a turn is open, a message is queued, or a send now or
	// a cancel is cutting a turn.
	errCompactBusy = errors.New("the conversation is not idle: a turn is running or a message is queued; compact once it is idle")
	// errCompactNotReady: the harness has not said Hello yet.
	errCompactNotReady = errors.New("the conversation's harness has not started yet; try again shortly")
	// errCompactNotRunning: no harness runs the session here.
	errCompactNotRunning = errors.New("the conversation's harness is not running (it went idle and was stopped, or the conversation ended); a compaction needs a running harness, so send a message first")
)

// contextCompacter is what a LabSession offers when it can send
// CompactContext; the hub's Session does.
type contextCompacter interface {
	CompactContext(ctx context.Context, requestID string) error
}

// compactRequest is a person's request to compact: its id (the
// CompactContext request id), who asked and when.
type compactRequest struct {
	id string
	by string
	at time.Time
	// over is closed when the request ends, which ends its deadline's wait.
	over chan struct{}
}

// defaultCompactDeadline is how long the run waits for a compaction's
// FINISHED: a little past the Claude harness's own bound (COMPACT_BOUND_MS,
// 10 minutes), so the harness answers first when it can. Past it a lost
// CompactContext frame, or a harness that broke the contract, would
// otherwise hold the session's messages for good.
const defaultCompactDeadline = 11 * time.Minute

// compactExpiredReason is the error of a compaction the run ended itself.
func compactExpiredReason(d time.Duration) string {
	return "no answer from the harness: the compaction did not finish within " + d.String() + ", so the server stopped waiting for it"
}

// compactionExpiredEvent is the FINISHED the run records in place of the
// harness's when a compaction's deadline passes (IMM-2455).
func compactionExpiredEvent(id string, d time.Duration) *harnessv1.FromHarness {
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: &harnessv1.AgentEvent{
		AgentId: "main",
		Kind: &harnessv1.AgentEvent_Compaction{Compaction: &harnessv1.Compaction{
			Phase: harnessv1.CompactionPhase_COMPACTION_PHASE_FINISHED, Trigger: harnessv1.CompactionTrigger_COMPACTION_TRIGGER_MANUAL,
			RequestId: id, Error: compactExpiredReason(d),
		}},
	}}}
}

// awaitDeadline hands c's id to the drive loop when its deadline passes
// before it ends, unless the run ends first.
func (r *sessionRun) awaitDeadline(c compactRequest) {
	expired, stop := r.c.compactTimer(r.c.compactDeadline)
	go func() {
		defer stop()
		select {
		case <-expired:
		case <-c.over:
			return
		case <-r.finished:
			return
		}
		select {
		case r.compactExpired <- c.id:
		case <-c.over:
		case <-r.finished:
		}
	}()
}

// compact asks the harness to compact the session's context on behalf
// of by (see above). It answers the request recorded, also for a repeat
// while one is pending (which sends nothing more). Refusals:
// errSessionEnded, errCompactNotReady, errCompactUnsupported,
// errCompactBusy. Any other error is the send's, after which nothing is
// pending.
func (r *sessionRun) compact(ctx context.Context, by string) (compactRequest, error) {
	r.mu.Lock()
	if r.closing {
		r.mu.Unlock()
		return compactRequest{}, errSessionEnded
	}
	if r.compacting.id != "" {
		c := r.compacting
		r.mu.Unlock()
		return c, nil
	}
	if !r.helloed {
		r.mu.Unlock()
		return compactRequest{}, errCompactNotReady
	}
	cc, ok := r.session.(contextCompacter)
	if !ok || !r.compactCapable {
		r.mu.Unlock()
		return compactRequest{}, errCompactUnsupported
	}
	if r.inFlight || r.turnOpenLocked() || r.nextUnsentLocked() >= 0 || r.interrupting != "" {
		r.mu.Unlock()
		return compactRequest{}, errCompactBusy
	}
	id, err := newUUID()
	if err != nil {
		r.mu.Unlock()
		return compactRequest{}, err
	}
	c := compactRequest{id: uuidString(id), by: by, at: r.c.now(), over: make(chan struct{})}
	r.compacting = c
	r.mu.Unlock()
	if err := cc.CompactContext(ctx, c.id); err != nil {
		r.mu.Lock()
		if r.compacting.id == c.id {
			r.compacting = compactRequest{}
			close(c.over)
		}
		r.mu.Unlock()
		return compactRequest{}, err
	}
	// The send only queued the frame: it can still be lost (a stream
	// replaced under it), so the hold has a deadline of its own.
	r.awaitDeadline(c)
	return c, nil
}

// followCompactionLocked notes a compaction event (IMM-2455): the FINISHED
// of the pending request ends the hold, and the slot this run holds goes
// to whatever is unsent, as after a cut turn. It reports whether it ended
// one. r.mu must be held.
func (r *sessionRun) followCompactionLocked(ev *harnessv1.AgentEvent) bool {
	c := ev.GetCompaction()
	if c == nil || c.GetPhase() != harnessv1.CompactionPhase_COMPACTION_PHASE_FINISHED {
		return false
	}
	if r.compacting.id == "" || c.GetRequestId() != r.compacting.id {
		return false
	}
	close(r.compacting.over)
	r.compacting, r.slotHandoff = compactRequest{}, true
	return true
}

// compactingNow reports whether a compaction is pending: the idle timer
// waits for it rather than stopping the harness under it.
func (r *sessionRun) compactingNow() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.compacting.id != ""
}

// ConversationContext is how full a session's context is (IMM-2455).
type ConversationContext struct {
	UsedTokens   int64     `json:"used_tokens" doc:"Tokens in the context at the reading: what the agent's next model call would send."`
	WindowTokens int64     `json:"window_tokens" doc:"The window used_tokens is measured against: the model's context window, or the smaller window the harness's SDK compacts at (Claude: the SDK's autocompact window, for example 200000 on a 1M-token model). 0 when the harness did not say."`
	Fraction     float64   `json:"fraction" doc:"used_tokens / window_tokens; 0 when window_tokens is 0. Above 1 when the context is over the window."`
	Estimated    bool      `json:"estimated" doc:"True when used_tokens is an estimate rather than a count. Claude: always true; the Agent SDK's getContextUsage answers from the last response's usage plus local estimates."`
	Model        string    `json:"model" doc:"The model the reading is for; empty when the harness did not say."`
	MeasuredAt   time.Time `json:"measured_at" doc:"When the server received the reading. The harness reads it after each turn of the root agent and after each compaction."`
}

// contextFrom is the API form of a ContextUsage received at at.
func contextFrom(cu *harnessv1.ContextUsage, at time.Time) *ConversationContext {
	out := &ConversationContext{
		UsedTokens: cu.GetUsedTokens(), WindowTokens: cu.GetWindowTokens(),
		Estimated: cu.GetEstimated(), Model: cu.GetModel(), MeasuredAt: at,
	}
	if out.WindowTokens > 0 {
		out.Fraction = float64(out.UsedTokens) / float64(out.WindowTokens)
	}
	return out
}

// contextUsageKind is the stored kind of a ContextUsage event (labEventKind);
// LatestSessionContextUsage and migration 000008's index spell it too.
const contextUsageKind = "context_usage"

// storedContext is the session's newest stored context reading, or nil
// when it has none (or it cannot be read back, which only drops the field).
func (a *SessionAPI) storedContext(ctx context.Context, row sqlc.Session) (*ConversationContext, error) {
	ev, err := a.q.LatestSessionContextUsage(ctx, row.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, a.internal(ctx, "read context usage", err)
	}
	var m harnessv1.FromHarness
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(ev.Event, &m); err != nil {
		return nil, nil
	}
	cu := m.GetAgentEvent().GetContextUsage()
	if cu == nil {
		return nil, nil
	}
	return contextFrom(cu, ev.ReceivedAt.Time), nil
}

// CompactSessionInput is the request of POST .../conversations/{conversationID}/compact.
type CompactSessionInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
}

// CompactConversationOutput is the response of POST .../conversations/{conversationID}/compact.
type CompactConversationOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		RequestID   string    `json:"request_id" doc:"The compaction's id: the compaction events that answer it carry it as request_id."`
		RequestedBy string    `json:"requested_by" doc:"Who asked: a user's OIDC subject, or token:<name> for a project token. A repeat answers the first request's."`
		RequestedAt time.Time `json:"requested_at" doc:"When the request was accepted."`
	}
}

// Compact is POST .../conversations/{conversationID}/compact (IMM-2455): it
// asks the harness to compact the context now (see above). 202: the harness
// has been asked; compaction events with request_id follow on the event
// stream, the last a FINISHED (with error when it failed), then a
// context_usage reading. 409: not idle, not running here or anywhere, not
// started, ended, or its run is on another server. 501: the harness cannot
// compact on request.
func (a *SessionAPI) Compact(ctx context.Context, in *CompactSessionInput) (*CompactConversationOutput, error) {
	defer a.wakeStream(in.SessionID)
	row, err := a.participantSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	r := a.runner.activeSession(uuidString(row.ID))
	if r == nil {
		cur, err := a.q.GetSession(ctx, row.ID)
		if err != nil {
			return nil, a.internal(ctx, "read session", err)
		}
		if sessionInFlightStatus(cur.Status) {
			return nil, huma.Error409Conflict("the conversation's run is on another server; try again there")
		}
		return nil, huma.Error409Conflict(errCompactNotRunning.Error())
	}
	by, _ := actorFromContext(ctx)
	c, err := r.compact(ctx, by)
	switch {
	case err == nil:
	case errors.Is(err, errCompactUnsupported):
		return nil, huma.Error501NotImplemented(err.Error())
	case errors.Is(err, errCompactBusy), errors.Is(err, errCompactNotReady), errors.Is(err, errSessionEnded):
		return nil, huma.Error409Conflict(err.Error())
	default:
		return nil, a.internal(ctx, "compact", err)
	}
	a.log.Info("compaction requested",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.String("compaction_id", c.id))
	out := &CompactConversationOutput{}
	out.Body.RequestID, out.Body.RequestedBy, out.Body.RequestedAt = c.id, c.by, c.at
	return out, nil
}
