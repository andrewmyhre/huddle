package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	coreserver "github.com/andrewmyhre/go-web-base/core/server"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Server-sent events for a session (IMM-2407).
//
// GET .../events/stream replaces the one-second poll of GET .../events. The
// design is a cursor over the stored events plus a wake-up:
//
//   - The stored events are the source of truth. A stream reads them after
//     its cursor (the last seq it sent), in pages, exactly as GET .../events
//     does, so what it sends is what the page endpoint returns.
//   - The eventBroker only says "something was stored for session X".
//     The run's writer calls notify after it stores a batch, and when the
//     run ends. The stream wakes and reads from its cursor again.
//   - The stream subscribes BEFORE it reads the backlog, so an append that
//     lands between the read and the wait still leaves a wake-up behind.
//     Reading from a cursor means no event is skipped, and the seq guard in
//     send means none is sent twice.
//   - A modest poll of the store backs the wake-up, so a session whose
//     run is on another server (or whose notify was lost) still streams.
//
// The broker is in memory: it works because one API replica serves dev and
// prod. A second replica would only receive wake-ups for runs on its own
// server and fall back to the poll for the rest; making them prompt needs a
// shared signal (Redis pub/sub or Postgres LISTEN/NOTIFY) calling notify.

const (
	// streamPage is the events read per query while draining a backlog.
	streamPage = 500
	// defaultStreamHeartbeat is how often a quiet stream writes a comment, so
	// a proxy does not close it as idle (nginx's proxy_read_timeout is 60s).
	defaultStreamHeartbeat = 15 * time.Second
	// defaultStreamPoll is how often a stream reads the store without a
	// wake-up: the fallback for a run on another server.
	defaultStreamPoll = 2 * time.Second
	// streamRecheckFailures is how many re-authorizations in a row may meet a
	// store outage (5xx) before the stream ends, retry-able: four beats, a minute.
	streamRecheckFailures = 4
	// defaultStreamsPerActor caps the streams one user (or one project
	// token) holds open; a browser tab holds one.
	defaultStreamsPerActor = 20
)

// eventBroker fans a "stored" signal out to the streams of a session.
type eventBroker struct {
	mu     sync.Mutex
	subs   map[string]map[*streamSub]struct{}
	actors map[string]int
}

func newEventBroker() *eventBroker {
	return &eventBroker{subs: map[string]map[*streamSub]struct{}{}, actors: map[string]int{}}
}

// streamSub is one stream's subscription. C holds at most one pending
// wake-up: several signals before the stream looks are one read.
type streamSub struct {
	C  chan struct{}
	b  *eventBroker
	id string
}

// subscribe registers a wake-up channel for session id.
func (b *eventBroker) subscribe(id string) *streamSub {
	s := &streamSub{C: make(chan struct{}, 1), b: b, id: id}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.subs[id] == nil {
		b.subs[id] = map[*streamSub]struct{}{}
	}
	b.subs[id][s] = struct{}{}
	return s
}

// close removes the subscription.
func (s *streamSub) close() {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	delete(s.b.subs[s.id], s)
	if len(s.b.subs[s.id]) == 0 {
		delete(s.b.subs, s.id)
	}
}

// notify wakes every stream of session id. It never blocks.
func (b *eventBroker) notify(id string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for s := range b.subs[id] {
		select {
		case s.C <- struct{}{}:
		default:
		}
	}
}

// count is the subscriptions held, for tests and the cap.
func (b *eventBroker) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, m := range b.subs {
		n += len(m)
	}
	return n
}

// acquire counts one more stream for actor, or reports false at the cap.
func (b *eventBroker) acquire(actor string, limit int) (release func(), ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.actors[actor] >= limit {
		return nil, false
	}
	b.actors[actor]++
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.actors[actor]--; b.actors[actor] <= 0 {
				delete(b.actors, actor)
			}
		})
	}, true
}

// StreamSessionEventsInput is the request of GET .../events/stream.
type StreamSessionEventsInput struct {
	ProjectID   string `path:"projectID" doc:"The project's id or its slug."`
	SessionID   string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	AfterSeq    int64  `query:"after_seq" default:"0" minimum:"0" doc:"Stream the events after this seq; 0 for all of them."`
	State       bool   `query:"state" default:"false" doc:"Also send the typed state events (IMM-2648): conversation, messages and queue, each when its content changes, and once on connect."`
	Delta       bool   `query:"delta" default:"false" doc:"With state=true: send the messages event in full once on connect, then as deltas (IMM-2658): only the messages that changed, each as GET returns it, with a version v. See docs/sessions.md, Message deltas. Without it every messages event carries every message."`
	LastEventID string `header:"Last-Event-ID" doc:"The id (seq) of the last event a reconnecting EventSource received. It takes precedence over after_seq."`
}

// StreamEvents is GET .../conversations/{conversationID}/events/stream: the
// stored events after a seq, then each new one as it is stored, as
// server-sent events. The permission, the own-only rule and the 404s are
// those of Events.
func (a *SessionAPI) StreamEvents(ctx context.Context, in *StreamSessionEventsInput) (*huma.StreamResponse, error) {
	return a.streamEvents(ctx, in, false)
}

// streamEvents is StreamEvents. sessionNames is the /sessions family's
// (IMM-2661): the state=true frame that carries the row is `event: session`
// with {"session":...,"view":...} where the /conversations stream sends
// `event: session` with {"session":...,"view":...}. Nothing else on
// the stream differs: stored events are sent as stored.
func (a *SessionAPI) streamEvents(ctx context.Context, in *StreamSessionEventsInput, sessionNames bool) (*huma.StreamResponse, error) {
	row, err := a.session(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	cursor := in.AfterSeq
	if id := strings.TrimSpace(in.LastEventID); id != "" {
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil || n < 0 {
			return nil, huma.Error400BadRequest("Last-Event-ID must be an event seq")
		}
		cursor = n
	}
	if cursor < 0 {
		return nil, huma.Error400BadRequest("after_seq may not be negative")
	}
	if in.State && !a.mayInProject(ctx, row.ProjectID, sessionsReadPermission) {
		return nil, huma.Error403Forbidden("state=true needs " + sessionsReadPermission.String() + " in the project")
	}
	if a.streamReauth == nil {
		// Fail closed: a stream that cannot be re-authorized is never opened.
		return nil, huma.Error503ServiceUnavailable("event streams are not configured on this server")
	}
	actor, _ := actorFromContext(ctx)
	limit := a.streamsPerActor
	if limit <= 0 {
		limit = defaultStreamsPerActor
	}
	release, ok := a.runner.broker.acquire(actor, limit)
	if !ok {
		return nil, huma.Error429TooManyRequests("too many open event streams; close one and retry")
	}
	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		defer release()
		hctx.SetHeader("Content-Type", "text/event-stream")
		hctx.SetHeader("Cache-Control", "no-cache, no-transform")
		// Tells nginx (the ingress) not to buffer this response.
		hctx.SetHeader("X-Accel-Buffering", "no")
		w := hctx.BodyWriter()
		flush := func() {}
		if f, ok := w.(http.Flusher); ok {
			flush = f.Flush
		}
		r, _ := humachi.Unwrap(hctx)
		a.serveEvents(hctx.Context(), w, flush, row, cursor, a.recheckOf(r), in.State, in.State && in.Delta, sessionNames)
	}}, nil
}

// serveEvents writes the stream for row from cursor until the session
// is no longer live and its backlog is drained, the client goes away (ctx),
// the server shuts down, a re-authorization fails, or a write fails.
// recheck is called on every heartbeat and returns the status the route's
// guard would answer the same credentials now (200 to continue).
func (a *SessionAPI) serveEvents(ctx context.Context, w io.Writer, flush func(), row sqlc.Session, cursor int64, recheck func(context.Context) int, withState, delta, sessionNames bool) {
	heartbeat, poll := a.streamHeartbeat, a.streamPoll
	if heartbeat <= 0 {
		heartbeat = defaultStreamHeartbeat
	}
	if poll <= 0 {
		poll = defaultStreamPoll
	}
	id := uuidString(row.ID)

	// Subscribe first: an event stored while the backlog is read leaves a
	// wake-up, so it is read on the next pass instead of being missed.
	sub := a.runner.broker.subscribe(id)
	defer sub.close()

	if _, err := io.WriteString(w, "retry: 2000\n\n"); err != nil {
		return
	}
	flush()

	// stop is closed when the server shuts down: core's http.Server has no
	// BaseContext, so a request's context is not cancelled by Shutdown, and
	// an open stream would hold it until its timeout. The runner's base
	// context is the serve context's child, cancelled at the same time.
	stop := a.runner.stopSignal()
	// errorFrame ends the stream with event: error. retry says whether
	// reconnecting can help; an unauthorized or poisoned stream must not loop.
	errorFrame := func(reason string, retry bool) {
		fmt.Fprintf(w, "event: error\ndata: {\"reason\":%q,\"retry\":%t}\n\n", reason, retry)
		flush()
	}
	fail := func(what string, err error) {
		a.log.Warn(what+" failed", zap.String("scope", "session-stream"), zap.String("session_id", id), zap.Error(err))
		errorFrame("stream_failed", true)
	}
	// send writes every stored event after the cursor, in pages. The seq
	// guard drops a row at or before the cursor, so no event is sent twice
	// however the pages overlap.
	send := func() (ok bool) {
		for {
			rows, err := a.q.ListSessionEventsAfter(ctx, sqlc.ListSessionEventsAfterParams{
				SessionID: row.ID, After: cursor, RowLimit: streamPage,
			})
			if err != nil {
				if ctx.Err() == nil {
					fail("list conversation events", err)
				}
				return false
			}
			// cut is set when the batch passed eventsPageBudget: the rest
			// of the page is read again from the cursor, so nothing is
			// skipped (IMM-2409). A batch always holds at least one event.
			cut, sent, size := false, 0, 0
			for _, r := range rows {
				if r.Seq <= cursor {
					continue
				}
				size += len(r.Event) + eventEnvelopeBytes
				if sent > 0 && size > eventsPageBudget {
					cut = true
					break
				}
				sent++
				data, err := eventData(r)
				if err != nil {
					// A poison row (stored JSON that does not decode) would
					// fail every read and, if the stream ended on it, every
					// reconnect from the same Last-Event-ID. Skip it: log it,
					// move the cursor past it and send a placeholder carrying
					// its seq, so the client sees the gap and its
					// Last-Event-ID advances.
					a.log.Warn("skipping an undecodable session event", zap.String("scope", "session-stream"),
						zap.String("session_id", id), zap.Int64("seq", r.Seq), zap.Error(err))
					data = []byte(fmt.Sprintf(`{"seq":%d,"reason":"undecodable"}`, r.Seq))
					if _, err := fmt.Fprintf(w, "id: %d\nevent: skipped\ndata: %s\n\n", r.Seq, data); err != nil {
						return false
					}
					cursor = r.Seq
					continue
				}
				if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", r.Seq, data); err != nil {
					return false
				}
				cursor = r.Seq
			}
			flush()
			if !cut && len(rows) < streamPage {
				return true
			}
		}
	}

	hb := time.NewTicker(heartbeat)
	defer hb.Stop()
	pt := time.NewTicker(poll)
	defer pt.Stop()
	rc := time.NewTicker(heartbeat)
	defer rc.Stop()
	recheckEvery, lastRecheck, failures := heartbeat, time.Now(), 0
	first := true
	state := streamState{delta: delta}
	for {
		// Live is decided BEFORE the read: if the session was not live
		// then, nothing can be stored after the read, so the read is the last.
		live, status, fresh := a.streamLive(ctx, row.ID, id)
		if !send() {
			return
		}
		if withState && !a.sendState(ctx, w, flush, row, fresh, &state, sessionNames) {
			return
		}
		if first && a.streamAfterBacklog != nil {
			a.streamAfterBacklog()
		}
		first = false
		if !live {
			// Ordering assumed here: when the stored status is not running,
			// every event of the run is already stored. It holds because a
			// run's exit does close(stopWriter); <-writerDone (the writer's
			// last flush stores the pending events) BEFORE finish writes the
			// final status (sessionRun.run), and flush stores a batch's
			// events before its status op (sessionRun.flush). A status
			// seen at a read is therefore never ahead of its events. A
			// superseded run's writes are fenced and never land.
			fmt.Fprintf(w, "event: end\ndata: {\"status\":%q}\n\n", status)
			flush()
			return
		}
		// Re-authorize when due, on every pass and not only on the heartbeat
		// beat: a stream that is never quiet must be checked too. A revoked
		// token, a signed-out session or a removed role binding ends it. A
		// 5xx (a store outage) is no verdict, so the stream goes on, but not
		// for ever: streamRecheckFailures in a row end it with a retry-able
		// unauthorized error, and the reconnect gets a real answer.
		if time.Since(lastRecheck) >= recheckEvery*3/4 {
			lastRecheck = time.Now()
			switch st := recheck(ctx); {
			case st >= 400 && st < 500:
				errorFrame("unauthorized", false)
				return
			case st >= 500:
				if failures++; failures >= streamRecheckFailures {
					errorFrame("unauthorized", true)
					return
				}
			default:
				failures = 0
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-rc.C:
		case <-stop:
			errorFrame("shutdown", true)
			return
		case <-sub.C:
		case <-pt.C:
		case <-hb.C:
			if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
				return
			}
			flush()
		}
	}
}

// streamLive reports whether the session can still store events: its
// run is in flight here, or its stored status says it is running (a run on
// another server). An idle, stopped, failed or interrupted session with
// no run here is not live; a message to an idle one resumes it, and the
// client opens a new stream then. A store error counts as live, so the next
// pass tries again. status is the stored status, for the end event; read is
// the row when this call read it (nil with a run in flight here), which the
// state events reuse instead of reading it again.
func (a *SessionAPI) streamLive(ctx context.Context, rowID pgtype.UUID, id string) (live bool, status string, read *sqlc.Session) {
	if a.runner.activeSession(id) != nil {
		return true, SessionRunning, nil
	}
	row, err := a.q.GetSession(ctx, rowID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Deleted (IMM-2449): nothing more can be stored, so the stream
		// ends, after the read, like one that ended any other way.
		return false, streamEndDeleted, nil
	}
	if err != nil {
		return ctx.Err() == nil, "", nil
	}
	return sessionInFlightStatus(row.Status), row.Status, &row
}

// streamEndDeleted is the status of the end event of a stream whose
// session was deleted (IMM-2449).
const streamEndDeleted = "deleted"

// eventData is the JSON of one stored event as GET .../events returns it.
func eventData(r sqlc.SessionEvent) ([]byte, error) {
	ev, err := labEventOf(r)
	if err != nil {
		return nil, err
	}
	return json.Marshal(ev)
}

// stopSignal is closed when the server shuts down; nil (never ready) before
// the runner starts.
func (c *sessionRunner) stopSignal() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.base == nil {
		return nil
	}
	return c.base.Done()
}

// recheckOf returns the function serveEvents calls on a heartbeat. It replays
// the stream's credentials (the Cookie and Authorization headers, nothing
// else) through the same session middleware, bearer middleware and guard as
// the original request, against a router that holds only this route
// (NewStreamReauth), and returns the status it answers.
func (a *SessionAPI) recheckOf(orig *http.Request) func(context.Context) int {
	return recheckWith(orig, a.streamReauth)
}

// recheckWith is recheckOf over any stream's reauth handler (the files stream, IMM-2563, shares it).
func recheckWith(orig *http.Request, reauth http.Handler) func(context.Context) int {
	return func(ctx context.Context) int {
		// A context of its own, not the stream's: the stream's carries the
		// session and token the original request resolved, which the session
		// middleware would leave in place for a cookie that is no longer known.
		rctx, cancel := context.WithTimeout(noteReadOnlyAuth(context.Background()), labWriteTimeout)
		defer cancel()
		stopOnGone := context.AfterFunc(ctx, cancel)
		defer stopOnGone()
		req := orig.Clone(rctx)
		req.Header = http.Header{}
		for _, k := range []string{"Cookie", "Authorization"} {
			// Only a header the request carried: bearerMiddleware tells "no
			// Authorization header" from an empty one by the key.
			if v := orig.Header[k]; len(v) > 0 {
				req.Header[k] = append([]string(nil), v...)
			}
		}
		req.Body = http.NoBody
		rec := &statusRecorder{header: http.Header{}, status: http.StatusOK}
		reauth.ServeHTTP(rec, req)
		return rec.status
	}
}

// statusRecorder keeps the status a handler answered and drops the body.
type statusRecorder struct {
	header http.Header
	status int
}

func (s *statusRecorder) Header() http.Header         { return s.header }
func (s *statusRecorder) WriteHeader(status int)      { s.status = status }
func (s *statusRecorder) Write(p []byte) (int, error) { return len(p), nil }

// NewStreamReauth gives c the handler its event streams re-authorize with
// (IMM-2407). It is a router of its own, built over the same Access (so the
// same guard, stores, slugs and token roles) and the same session store as
// the real one, with one route: the stream's own path and permission, whose
// handler runs the stream's session lookup (so a ReadOwn caller is
// held to its own sessions) and answers 200 with nothing. Any other
// answer is what the real route would now refuse with.
func NewStreamReauth(a *Access, sessions SessionStore, c *SessionAPI) error {
	core := coreserver.NewRouter("reauth", "0").
		WithResources(resourceRegistry()).
		WithGuard(a.Guard()).
		WithMiddleware(a.Middleware()...)
	if sessions != nil {
		core = core.WithAuth(sessions, nil, SessionCookie)
	}
	r := Adopt(core, a)
	if err := Register(r, Operation{
		OperationID: "reauth-stream-conversation-events", Method: http.MethodGet, Path: ConversationEventsStreamPath,
		Permission: InProject(Permission{Resource: AgentMessages, Verb: Read}),
	}, c.reauthEvents); err != nil {
		return err
	}
	// The /sessions stream (IMM-2661) is re-authorized on its own path: a
	// recheck replays the request into this router, which would answer 404
	// for a path it has no route for and end the stream as unauthorized.
	if err := Register(r, Operation{
		OperationID: "reauth-stream-session-events", Method: http.MethodGet, Path: SessionsPathOf(ConversationEventsStreamPath),
		Permission: InProject(Permission{Resource: AgentMessages, Verb: Read}),
	}, c.reauthSessionEvents); err != nil {
		return err
	}
	h, err := r.Build(a.g.log)
	if err != nil {
		return err
	}
	c.streamReauth = h
	return nil
}

// reauthEvents is the handler of NewStreamReauth's route.
func (a *SessionAPI) reauthEvents(ctx context.Context, in *StreamSessionEventsInput) (*huma.StreamResponse, error) {
	row, err := a.session(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	// The state stream needs more than the events stream (IMM-2648).
	if in.State && !a.mayInProject(ctx, row.ProjectID, sessionsReadPermission) {
		return nil, huma.Error403Forbidden("state=true needs " + sessionsReadPermission.String() + " in the project")
	}
	return &huma.StreamResponse{Body: func(huma.Context) {}}, nil
}

// labEventOf is the JSON object GET .../events returns for a stored event.
func labEventOf(r sqlc.SessionEvent) (LabEvent, error) {
	var ev any
	if err := json.Unmarshal(r.Event, &ev); err != nil {
		return LabEvent{}, err
	}
	return LabEvent{Seq: r.Seq, ReceivedAt: r.ReceivedAt.Time, Kind: r.Kind, Event: ev}, nil
}
