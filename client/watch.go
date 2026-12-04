package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Handlers are Watch's callbacks: one optional func per event kind of
// proto/huddle/harness/v1/harness.proto, and Any for every event. A nil
// field is skipped, and its event is not decoded into its struct. Watch
// itself reads only what it needs whatever is set: the parent_agent_id of
// every agent_started, and for a response's Watch the prompt of every
// turn_started and turn_completed; one of those it cannot read is skipped
// rather than ending Watch, unless its own handler is set. For each event
// the kind's handler runs first, then Any. A handler's error stops Watch,
// which returns it; StopWatch stops it with a nil error.
type Handlers struct {
	AgentStarted           func(AgentStarted) error
	StateChanged           func(StateChanged) error
	ToolStarted            func(ToolStarted) error
	ToolFinished           func(ToolFinished) error
	TurnStarted            func(TurnStarted) error
	TurnCompleted          func(TurnCompleted) error
	Message                func(Message) error
	AgentFinished          func(AgentFinished) error
	Hook                   func(Hook) error
	ProviderError          func(ProviderError) error
	Compaction             func(Compaction) error
	WorkspaceChanged       func(WorkspaceChanged) error
	TaskUpdated            func(TaskUpdated) error
	Progress               func(Progress) error
	Usage                  func(Usage) error
	ContextUsage           func(ContextUsage) error
	AgentModelChanged      func(AgentModelChanged) error
	BackgroundTasksChanged func(BackgroundTasksChanged) error
	PermissionRequested    func(PermissionRequested) error
	PermissionResolved     func(PermissionResolved) error
	Thought                func(Thought) error
	QuestionAsked          func(QuestionAsked) error
	QuestionAnswered       func(QuestionAnswered) error
	PromptConsumed         func(PromptConsumed) error
	Hello                  func(Hello) error
	Heartbeat              func(Heartbeat) error
	Snapshot               func(Snapshot) error
	RepoCloneReport        func(RepoCloneReport) error
	// Any gets every event, as ListEvents answers it, those of a kind
	// this client does not know included.
	Any func(Event) error
}

// StopWatch is the error a handler returns to stop Watch without an
// error: Watch returns nil.
var StopWatch = errors.New("stop watching")

// ErrNoClient is SendMessageResponse.Watch's error for a response that did
// not come from SendMessage, so it has no client to watch with.
var ErrNoClient = errors.New("the response did not come from SendMessage, so it has no client")

// WatchOption configures Watch.
type WatchOption func(*watchConfig)

type watchConfig struct {
	afterSeq int64
}

// AfterSeq makes Watch deliver only the events after seq (EventMeta.Seq),
// to resume a watch without duplicates: pass the last Seq you handled, or
// a DecodeError's Seq to skip that event. Watch still reads the events up
// to it first, without delivering them, to learn each agent's parent
// (AgentMeta.ParentAgentID), in pages of 1000: a 5000-event history is 5
// extra requests. The session's live view is not used for parents instead,
// because it holds only the agents of the harness running now, and a
// resumed session's earlier agents would silently lose theirs.
func AfterSeq(seq int64) WatchOption {
	return func(c *watchConfig) { c.afterSeq = seq }
}

// Polling. Vars so the tests can shorten them.
var (
	// watchPollInterval is how long Watch waits between polls while it
	// has every stored event.
	watchPollInterval = 500 * time.Millisecond
	// watchStatusEvery is how often, at most, Watch reads the session's
	// status while it has every stored event.
	watchStatusEvery = 2 * time.Second
	// watchReplyGrace is how long SendMessageResponse.Watch waits for a
	// turn's TurnCompleted event after the session says the turn
	// completed: the status and messages lead the stored events by up to
	// one write.
	watchReplyGrace = 10 * time.Second
)

// sessionEnds reports whether a session in status will store no more
// events unless sent a message: stopped and failed are final, and
// interrupted needs a message to resume. Running and idle go on: an idle
// session is between turns, and its next message continues its events.
func sessionEnds(status string) bool {
	switch status {
	case "stopped", "failed", "interrupted":
		return true
	}
	return false
}

// Watch delivers the session's events to h, in seq order and without
// duplicates, from its first stored event (or after AfterSeq), and blocks
// until one of:
//
//   - ctx ends: ctx's error. ctx is checked before each event, so a
//     handler that cancels it gets no further event;
//   - a handler returns an error: that error, or nil for StopWatch;
//   - the session ends (stopped, failed or interrupted) and every event it
//     stored has been delivered: nil. An idle session does not end Watch,
//     because its next message continues it; stop it from a handler (say,
//     on the TurnCompleted you were waiting for) or with ctx. An
//     interrupted session can be resumed by a message, but Watch has
//     returned by then: call it again with AfterSeq;
//   - an API error: the error. A poll that fails transiently (a network
//     error, or a 502, 503 or 504, as while the API restarts) is retried
//     as WaitForReply retries, waiting 0.5s and doubling up to 5s, until
//     the failures have lasted 30 seconds in a row; any other error
//     answer, a 404 for an unknown session among them, ends it at once;
//   - an event cannot be decoded, of a kind with a handler (or not an
//     event at all): a *DecodeError with its kind and Seq. Enum values the
//     client does not know are not an error (see Enum).
//
// Watch first reads the stored events to the end with ListEvents. While the
// session has a run in flight (running or queued) it then follows the
// session's event stream from the last seq it has (IMM-2467), reading
// the session's status when the stream ends or has been quiet for 30
// seconds. The stream ends whenever the session is not live (idle included);
// Watch then polls ListEvents every 500ms and the status at most every 2s,
// and follows the stream again at the first status read that finds the
// session running or queued. It polls throughout when the stream is
// unavailable (404, 405, 501, 429, an answer that is not an event stream,
// 90 seconds of failures, or WithoutEventStream). A 401 or 403 from the
// stream is returned, and so is an error frame the server closed it with
// for good (*StreamError).
func (c *Client) Watch(ctx context.Context, projectID, sessionID string, h Handlers, opts ...WatchOption) error {
	if err := checkIDs("Watch", "project", projectID, "session", sessionID); err != nil {
		return err
	}
	var cfg watchConfig
	for _, o := range opts {
		o(&cfg)
	}
	w := &watcher{c: c, projectID: projectID, sessionID: sessionID, h: h, deliverAfter: cfg.afterSeq, started: true}
	return w.run(ctx)
}

// Watch watches the session the message went to, as Client.Watch does,
// from the message's turn until that turn completes:
//
//   - the message started the session: every event from the first;
//     otherwise from the TurnStarted carrying its PromptID, so the events
//     of the turns before a queued message's are not delivered;
//   - a message folded into a turn already running has no TurnStarted of
//     its own, only a TurnCompleted naming it with that turn's TurnID
//     (docs/harness-contract.md): delivery then starts at that turn's
//     latest TurnStarted, read again (a turn id is unique within the
//     session since IMM-2209, but a log written before then may reuse one
//     after a resume, and the latest is the one folded into), and the turn
//     is seen whole up to
//     the message's TurnCompleted. That includes the TurnCompleted of the
//     prompt it was folded into when the host's completion precedes it, as
//     the Claude harness emits them (closeTurn in
//     harnesses/claude/src/mapper.ts); the contract does not require that
//     order. When that TurnStarted is not in the log, only the
//     TurnCompleted is delivered;
//   - it returns once the TurnCompleted carrying its PromptID has been
//     handled: nil when the turn succeeded, a *TurnFailedError with the
//     server's reason when it failed (as WaitForReply). A handler that
//     returns StopWatch from that TurnCompleted makes it nil even for a
//     failed turn: StopWatch always means nil;
//   - the session stops running before the turn completes (stopped,
//     failed, interrupted, or idle with the message never sent; a message
//     still queued on an idle or interrupted session is waited for, since
//     the server resumes it to send it): a *SessionEndedError with its
//     status;
//   - otherwise as Client.Watch: ctx's error, a handler's error (nil for
//     StopWatch), or an API error.
//
// It reads the session's events from the first, so it can find the turn
// and each agent's parent. A response not from SendMessage has no client
// to watch with: ErrNoClient. One with no PromptID (a server before
// IMM-2198): ErrNoPromptID.
func (r *SendMessageResponse) Watch(ctx context.Context, h Handlers) error {
	if r == nil || r.client == nil {
		return ErrNoClient
	}
	if r.PromptID == "" {
		return ErrNoPromptID
	}
	if err := r.checkIDs("Watch"); err != nil {
		return err
	}
	return r.watch(ctx, h, nil)
}

// checkIDs is checkIDs for the response's project, session and prompt
// ids: a blank but not empty prompt id wraps both ErrMissingID and
// ErrNoPromptID. The caller has already refused an empty prompt id.
func (r *SendMessageResponse) checkIDs(method string) error {
	if err := checkIDs(method, "project", r.projectID, "session", r.SessionID); err != nil {
		return err
	}
	if strings.TrimSpace(r.PromptID) == "" {
		return fmt.Errorf("client: %s: prompt %w (%w)", method, ErrMissingID, ErrNoPromptID)
	}
	return nil
}

// watch is Watch with fromMessage, when set, answering in place of the
// stored message's result when the turn's TurnCompleted never arrives.
func (r *SendMessageResponse) watch(ctx context.Context, h Handlers, fromMessage func(*SessionMessage) error) error {
	w := &watcher{
		c: r.client, projectID: r.projectID, sessionID: r.SessionID, h: h,
		promptID: r.PromptID, started: r.Session != nil, fromMessage: fromMessage,
	}
	return w.run(ctx)
}

// watcher is one Watch.
type watcher struct {
	// ctx is run's, for logging.
	ctx                  context.Context
	c                    *Client
	projectID, sessionID string
	h                    Handlers
	// deliverAfter: events at or before it are read but not delivered.
	deliverAfter int64
	// started: delivery has begun. False for a response's Watch on an
	// existing session until its TurnStarted.
	started bool
	// promptID, for a response's Watch: the turn to follow and end on.
	promptID string
	// parents is each agent's parent, from its AgentStarted.
	parents map[string]string
	// turnStart, for a response's Watch: the seq of each turn id's latest
	// TurnStarted, to deliver a folded prompt's turn from its start.
	turnStart map[string]int64
	// fromMessage, when set, is the answer from the stored message when
	// a response's TurnCompleted never arrives (see run).
	fromMessage func(*SessionMessage) error
	// lost is whether the harness was lost at the last status poll
	// (WithLogger).
	lost bool
	// tools is each tool call's name, from its ToolStarted, for logging a
	// ToolFinished, which carries only the call's id.
	tools map[string]string
	// failingSince is when the failures that ended run began, when a
	// transient failure spent the retries; quiet leaves that final
	// failure unlogged, for WaitForReply, which carries on (and logs it if
	// it fails too).
	failingSince time.Time
	quiet        bool
}

// retry is r.after for one of run's polls, noting when the failures began
// when it gives up on a transient one.
func (w *watcher) retry(ctx context.Context, r *retrier, err error) error {
	out := r.after(ctx, err)
	if out != nil && !r.failingSince.IsZero() {
		w.failingSince = r.failingSince
		if !w.quiet {
			w.c.logRetriesSpent(ctx, r.failingSince, out)
		}
	}
	return out
}

// replyDone is how a response's Watch ended once its turn completed.
type replyDone struct{ err error }

func (w *watcher) run(ctx context.Context) error {
	w.ctx = ctx
	w.parents, w.turnStart, w.tools = map[string]string{}, map[string]int64{}, map[string]string{}
	var (
		cursor int64 // the last seq read
		// The events and the status are retried apart, so one that keeps
		// failing is not reset by the other succeeding.
		eventsRetry retrier
		statusRetry retrier
		lastStatus  time.Time
		ended       bool      // the session ended: drain, then return
		endErr      error     // what to return once drained
		doneSince   time.Time // a response's turn completed by the session, not yet by its event
		doneMessage *SessionMessage
		// st follows the event stream while it can (IMM-2467); nil means
		// the pages are polled. probing: the stream is not open (the stored
		// events have not been read to the end yet, or it ended with the
		// run): it opens, from the cursor, at the first status read that
		// finds the session running or queued.
		// forceStatus: read the session now.
		st          *eventStream
		probing     = !w.c.noStream
		forceStatus bool
	)
	defer func() {
		if st != nil {
			st.close()
		}
	}()
	// stopStream drops the stream for the rest of the watch: the pages
	// carry on from the cursor.
	stopStream := func() {
		if st != nil {
			st.close()
			st = nil
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ended {
			stopStream()
		}
		var page []storedEvent
		if st != nil {
			if !forceStatus {
				wait := replyStreamRecheck
				if !doneSince.IsZero() {
					wait = watchPollInterval
				}
				it, err := st.next(ctx, wait)
				if err != nil {
					var unavailable *errStreamUnavailable
					if !errors.As(err, &unavailable) {
						return err
					}
					stopStream()
					continue
				}
				switch it.kind {
				case itemEvent:
					page = []storedEvent{it.ev}
				case itemSkipped:
					if it.seq > cursor {
						cursor = it.seq
					}
					continue
				case itemEnd:
					// Every event is delivered: the session decides what
					// is left (its status), and the pages poll from here.
					// The stream opens again, from the cursor, at the first
					// status read that finds the session live.
					stopStream()
					probing, forceStatus = true, true
					continue
				case itemTimer:
					// A quiet stream: read the session once.
					forceStatus = true
				}
			}
		} else {
			var err error
			page, err = w.c.listStoredEvents(polling(ctx), w.projectID, w.sessionID, cursor)
			if err != nil {
				if err := w.retry(ctx, &eventsRetry, err); err != nil {
					return err
				}
				continue
			}
			eventsRetry.reset()
		}
		fresh := false
	events:
		for _, s := range page {
			// Checked per event, not only per page, so a handler that
			// cancels ctx (or calls a Watcher's Stop) gets no further
			// event.
			if err := ctx.Err(); err != nil {
				return err
			}
			if s.Seq <= cursor {
				continue
			}
			fresh = true
			cursor = s.Seq
			if err := w.handle(s); err != nil {
				var done replyDone
				var back rewind
				switch {
				case errors.As(err, &done):
					return done.err
				case errors.As(err, &back):
					// The turn's start is read again, from the pages.
					stopStream()
					cursor, fresh = back.after, true
					break events
				case errors.Is(err, StopWatch):
					return nil
				}
				return err
			}
		}
		if fresh {
			continue
		}
		// Every stored event has been read.
		if ended {
			return endErr
		}
		if forceStatus || lastStatus.IsZero() || time.Since(lastStatus) >= watchStatusEvery {
			d, err := w.c.GetSession(polling(ctx), w.projectID, w.sessionID)
			if err != nil {
				if err := w.retry(ctx, &statusRetry, err); err != nil {
					return err
				}
				continue
			}
			statusRetry.reset()
			lastStatus, forceStatus = time.Now(), false
			w.c.logLost(ctx, w.sessionID, d, &w.lost)
			status := d.Session.Status
			if w.promptID == "" {
				if sessionEnds(status) {
					// Read once more: events the session stored before
					// its final status may have landed since this page.
					ended = true
					continue
				}
			} else {
				m := findPrompt(d.Messages, w.promptID)
				switch {
				case m == nil:
					return fmt.Errorf("%w: %s", ErrPromptNotFound, w.promptID)
				case m.CompletedAt != nil:
					// The turn completed, but its event has not been read
					// yet: wait for it, a while.
					if doneSince.IsZero() {
						doneSince, doneMessage = time.Now(), m
					}
				case !stillToCome(m, status):
					ended, endErr = true, &SessionEndedError{Status: status}
					continue
				}
			}
			if probing && (status == sessionRunning || status == sessionQueued) {
				// A session with a run in flight: follow its events from
				// the cursor instead of polling the pages. An idle one is
				// not followed: the server would end the stream at once.
				probing = false
				st = w.c.openEventStream(ctx, w.projectID, w.sessionID, cursor)
			}
		}
		if !doneSince.IsZero() && time.Since(doneSince) >= watchReplyGrace {
			// The completion event never arrived (a dropped write): answer
			// from the message, as WaitForReply would.
			if w.fromMessage != nil {
				return w.fromMessage(doneMessage)
			}
			return turnResult(doneMessage.Success != nil && *doneMessage.Success, doneMessage.Failure, doneMessage.Error)
		}
		forceStatus = false
		if st != nil {
			// The stream is the wait.
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(watchPollInterval):
		}
	}
}

func (e replyDone) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return "the reply's turn completed"
}

func findPrompt(ms []SessionMessage, promptID string) *SessionMessage {
	for i := range ms {
		if ms[i].PromptID == promptID {
			return &ms[i]
		}
	}
	return nil
}

func turnResult(success bool, failure, reason string) error {
	if success {
		return nil
	}
	return &TurnFailedError{Failure: failure, Reason: reason}
}

// handle reads one stored event: it learns an agent's parent, and
// delivers the event when delivery has begun. A response's Watch also
// follows the turns: it answers a rewind when its prompt was folded into a
// turn already open, and a replyDone once its turn's TurnCompleted has been
// delivered.
func (w *watcher) handle(s storedEvent) error {
	env, err := openEnvelope(s)
	if err != nil {
		return &DecodeError{Seq: s.Seq, Kind: s.Kind, Err: err}
	}
	if env.agent && s.Kind == "agent_started" {
		var p struct {
			ParentAgentID string `json:"parent_agent_id"`
		}
		// A malformed one teaches nothing; it is an error only if its
		// handler is set (deliver).
		if unmarshalPayload(env.payload, &p) == nil {
			w.parents[env.agentID] = p.ParentAgentID
		}
	}
	if env.agent && s.Kind == "tool_started" && w.c.log != nil {
		var p struct {
			ToolCallID string `json:"tool_call_id"`
			Name       string `json:"name"`
		}
		if unmarshalPayload(env.payload, &p) == nil && p.ToolCallID != "" {
			w.tools[p.ToolCallID] = p.Name
		}
	}
	var turn struct {
		TurnID   string `json:"turn_id"`
		PromptID string `json:"prompt_id"`
		Success  bool   `json:"success"`
		Error    string `json:"error"`
		Failure  Enum   `json:"failure"`
	}
	ours := false
	if w.promptID != "" && env.agent && (s.Kind == "turn_started" || s.Kind == "turn_completed") &&
		unmarshalPayload(env.payload, &turn) == nil {
		ours = turn.PromptID == w.promptID
		switch {
		case s.Kind == "turn_started":
			w.turnStart[turn.TurnID] = s.Seq
			if ours {
				w.started = true
			}
		case ours && !w.started:
			// A prompt folded into a turn already running gets a
			// TurnCompleted naming it, with that turn's id, and no
			// TurnStarted of its own (docs/harness-contract.md). Deliver
			// from that turn's start, read again, else just this event.
			w.started = true
			if start, ok := w.turnStart[turn.TurnID]; ok && turn.TurnID != "" {
				return rewind{after: start - 1}
			}
		}
	}
	if !w.started || s.Seq <= w.deliverAfter {
		return nil
	}
	// Logged as delivered, so once: run drops a seq it has read, and a
	// rewind re-reads only events read before delivery began.
	w.c.logEvent(w.ctx, w.sessionID, s, env, w.tools)
	if err := w.deliver(s, env); err != nil {
		var de *DecodeError
		if errors.As(err, &de) {
			de.Kind = s.Kind
		}
		return err
	}
	if ours && s.Kind == "turn_completed" {
		return replyDone{err: turnResult(turn.Success, turnFailures[string(turn.Failure)], turn.Error)}
	}
	return nil
}

// rewind is handle's answer for a folded prompt: read again after seq
// after, delivering.
type rewind struct{ after int64 }

func (r rewind) Error() string { return "read the folded prompt's turn again" }

// deliver calls the kind's handler, then Any.
func (w *watcher) deliver(s storedEvent, env envelope) error {
	h := &w.h
	meta := EventMeta{Seq: s.Seq, ReceivedAt: s.ReceivedAt}
	am := AgentMeta{EventMeta: meta, AgentID: env.agentID, ParentAgentID: w.parents[env.agentID], AgentSeq: env.agentSeq, At: env.at}
	p := env.payload
	var err error
	switch {
	case !env.agent:
		switch s.Kind {
		case "hello":
			err = decodeHarness(h.Hello, p, meta)
		case "heartbeat":
			err = decodeHarness(h.Heartbeat, p, meta)
		case "snapshot":
			err = decodeHarness(h.Snapshot, p, meta)
		case "repo_clone":
			// The server files the harness's repo_clone_report under the
			// kind repo_clone, with the body {"repo_clone": {...}}.
			err = decodeHarness(h.RepoCloneReport, p, meta)
		}
	default:
		switch s.Kind {
		case "agent_started":
			err = decodeAgent(h.AgentStarted, p, am, nil)
		case "state_changed":
			err = decodeAgent(h.StateChanged, p, am, nil)
		case "tool_started":
			err = decodeAgent(h.ToolStarted, p, am, nil)
		case "tool_finished":
			err = decodeAgent(h.ToolFinished, p, am, nil)
		case "turn_started":
			err = decodeAgent(h.TurnStarted, p, am, nil)
		case "turn_completed":
			err = decodeAgent(h.TurnCompleted, p, am, nil)
		case "message":
			err = decodeAgent(h.Message, p, am, nil)
		case "agent_finished":
			err = decodeAgent(h.AgentFinished, p, am, nil)
		case "hook":
			err = decodeAgent(h.Hook, p, am, nil)
		case "provider_error":
			err = decodeAgent(h.ProviderError, p, am, nil)
		case "compaction":
			err = decodeAgent(h.Compaction, p, am, nil)
		case "workspace_changed":
			err = decodeAgent(h.WorkspaceChanged, p, am, nil)
		case "task_updated":
			err = decodeAgent(h.TaskUpdated, p, am, nil)
		case "progress":
			err = decodeAgent(h.Progress, p, am, nil)
		case "usage":
			err = decodeAgent(h.Usage, p, am, nil)
		case "agent_model_changed":
			err = decodeAgent(h.AgentModelChanged, p, am, nil)
		case "context_usage":
			err = decodeAgent(h.ContextUsage, p, am, nil)
		case "background_tasks_changed":
			err = decodeAgent(h.BackgroundTasksChanged, p, am, nil)
		case "permission_requested":
			err = decodeAgent(h.PermissionRequested, p, am, nil)
		case "permission_resolved":
			err = decodeAgent(h.PermissionResolved, p, am, nil)
		case "thought":
			err = decodeAgent(h.Thought, p, am, nil)
		case "question_asked":
			err = decodeAgent(h.QuestionAsked, p, am, nil)
		case "question_answered":
			err = decodeAgent(h.QuestionAnswered, p, am, nil)
		case "prompt_consumed":
			err = decodeAgent(h.PromptConsumed, p, am, nil)
		}
	}
	if err != nil {
		return err
	}
	if h.Any == nil {
		return nil
	}
	ev, err := s.public()
	if err != nil {
		return &DecodeError{Seq: s.Seq, Kind: s.Kind, Err: err}
	}
	return h.Any(ev)
}

// watchPageLimit is the page Watch asks for: the server's maximum, since
// Watch reads every event from the first (the server's default is 500). A
// var so the tests can measure it.
var watchPageLimit = 1000

// listStoredEvents is ListEvents with each payload kept as raw JSON.
func (c *Client) listStoredEvents(ctx context.Context, projectID, sessionID string, afterSeq int64) ([]storedEvent, error) {
	q := url.Values{}
	q.Set("after_seq", strconv.FormatInt(afterSeq, 10))
	q.Set("limit", strconv.Itoa(watchPageLimit))
	var out struct {
		Events []storedEvent `json:"events"`
	}
	if err := c.do(ctx, http.MethodGet, sessionPath(projectID, sessionID, "/events"), q, nil, &out); err != nil {
		return nil, err
	}
	return out.Events, nil
}

// retrier is the retry of a poll that failed, shared by WaitForReply and
// Watch: a transient failure (transientPollError) is retried after the
// first wait, doubled each time up to the cap, until the failures have
// lasted the budget in a row.
type retrier struct {
	failingSince time.Time // zero while the last poll succeeded
	wait         time.Duration
}

func (r *retrier) reset() { r.failingSince, r.wait = time.Time{}, 0 }

// after is nil once it has waited to retry err, else the error to return:
// ctx's, err itself when it is not transient or the budget is spent.
func (r *retrier) after(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if !transientPollError(err) {
		return err
	}
	if r.failingSince.IsZero() {
		r.failingSince, r.wait = time.Now(), replyRetryFirst
	}
	if time.Since(r.failingSince) >= replyRetryBudget {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(r.wait):
	}
	r.wait = min(2*r.wait, replyRetryMax)
	return nil
}
