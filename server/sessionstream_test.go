package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// sseFrame is one parsed server-sent event (or comment).
type sseFrame struct {
	id, event, data, comment string
}

// sseStream is an open GET .../events/stream.
type sseStream struct {
	resp   *http.Response
	frames chan sseFrame
	cancel context.CancelFunc
}

// openStream opens the stream of session id on a real HTTP server over
// the rig's router, as the signed-in test user. header adds request headers.
func (rig *convAPIRig) openStream(t *testing.T, srv *httptest.Server, project, id, query string, header map[string]string) *sseStream {
	t.Helper()
	return rig.openStreamAt(t, srv, ConversationEventsStreamPath, project, id, query, header)
}

// openStreamAt is openStream at a path template: the /conversations stream's
// or the /sessions one (IMM-2661).
func (rig *convAPIRig) openStreamAt(t *testing.T, srv *httptest.Server, tmpl, project, id, query string, header map[string]string) *sseStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+sessionPath(tmpl, project, id)+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	s := &sseStream{resp: resp, frames: make(chan sseFrame, 4096), cancel: cancel}
	if resp.StatusCode != http.StatusOK {
		return s
	}
	go func() {
		defer close(s.frames)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		var f sseFrame
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if f != (sseFrame{}) {
					s.frames <- f
				}
				f = sseFrame{}
			case strings.HasPrefix(line, ":"):
				f.comment = strings.TrimSpace(line[1:])
			case strings.HasPrefix(line, "id: "):
				f.id = line[4:]
			case strings.HasPrefix(line, "event: "):
				f.event = line[7:]
			case strings.HasPrefix(line, "data: "):
				f.data = line[6:]
			}
		}
	}()
	t.Cleanup(s.close)
	return s
}

func (s *sseStream) close() {
	s.cancel()
	_ = s.resp.Body.Close()
}

// next returns the next frame that is not the retry preamble, or fails.
func (s *sseStream) next(t *testing.T, what string) sseFrame {
	t.Helper()
	for {
		select {
		case f, ok := <-s.frames:
			if !ok {
				t.Fatalf("stream closed while waiting for %s", what)
			}
			if f.id == "" && f.event == "" && f.data == "" && f.comment == "" {
				continue
			}
			return f
		case <-time.After(loadFactor * 5 * time.Second):
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// nextEvent returns the next data event (id and data), skipping comments.
func (s *sseStream) nextEvent(t *testing.T, what string) sseFrame {
	t.Helper()
	for {
		f := s.next(t, what)
		if f.comment != "" && f.id == "" && f.event == "" {
			continue
		}
		return f
	}
}

// storedSeqs is the seqs GET .../events returns for the session.
func (rig *convAPIRig) storedSeqs(t *testing.T, id string) []LabEvent {
	t.Helper()
	rec := rig.do(t, http.MethodGet, convPath(ConversationEventsPath, rig.project, id)+"?limit=1000", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("events = %d: %s", rec.Code, rec.Body)
	}
	var out ListConversationEventsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Events
}

func streamServer(t *testing.T, rig *convAPIRig) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(rig.h)
	// Open streams never end by themselves, and Close waits for them.
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	return srv
}

// seededSession stores a running session with no run in flight
// here (as one run by another server) holding events 1..n.
func (rig *convAPIRig) seededSession(t *testing.T, n int) (string, pgtype.UUID) {
	t.Helper()
	cid, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	var pid pgtype.UUID
	if err := pid.Scan(rig.project); err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	rig.db.convs[cid] = sqlc.Session{ID: cid, ProjectID: pid, Status: SessionRunning}
	rig.db.mu.Unlock()
	for i := 1; i <= n; i++ {
		rig.appendEvent(cid, int64(i))
	}
	return uuidString(cid), cid
}

func (rig *convAPIRig) appendEvent(cid pgtype.UUID, seq int64) {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	rig.db.events[cid] = append(rig.db.events[cid], sqlc.SessionEvent{
		SessionID: cid, Seq: seq, ReceivedAt: pgtype.Timestamptz{Time: time.Unix(seq, 0).UTC(), Valid: true},
		Kind: "message", Event: []byte(fmt.Sprintf(`{"n":%d}`, seq)),
	})
}

func (rig *convAPIRig) setStatus(cid pgtype.UUID, status string) {
	rig.db.mu.Lock()
	c := rig.db.convs[cid]
	c.Status = status
	rig.db.convs[cid] = c
	rig.db.mu.Unlock()
}

// TestStreamBacklogLiveAndEnd: the stream sends the stored backlog exactly as
// GET .../events returns it, then the events of a follow-up message as they
// are stored, in seq order with none twice, and ends with an end event once
// the session is stopped.
func TestStreamBacklogLiveAndEnd(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	rig.api.streamPoll = time.Hour // only the run's wake-ups deliver the live events
	var backlog []LabEvent
	waitUntil(t, "the first turn's events stored", func() bool {
		backlog = rig.storedSeqs(t, c.ID)
		return len(backlog) > 0 && backlog[len(backlog)-1].Kind == "turn_completed"
	})
	if len(backlog) < 2 {
		t.Fatalf("backlog = %d events, want several", len(backlog))
	}

	s := rig.openStream(t, srv, rig.project, c.ID, "", nil)
	if ct := s.resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q", ct)
	}
	if h := s.resp.Header.Get("X-Accel-Buffering"); h != "no" {
		t.Errorf("X-Accel-Buffering = %q, want no", h)
	}
	last := int64(0)
	read := func(want LabEvent) {
		f := s.nextEvent(t, fmt.Sprintf("event %d", want.Seq))
		var got LabEvent
		if err := json.Unmarshal([]byte(f.data), &got); err != nil {
			t.Fatalf("data %q: %v", f.data, err)
		}
		if f.id != strconv.FormatInt(got.Seq, 10) || got.Seq != last+1 {
			t.Fatalf("id %q seq %d after %d: not the next event", f.id, got.Seq, last)
		}
		if want.Seq != 0 && (got.Seq != want.Seq || got.Kind != want.Kind) {
			t.Fatalf("event = %d %s, want %d %s", got.Seq, got.Kind, want.Seq, want.Kind)
		}
		last = got.Seq
	}
	for _, w := range backlog {
		read(w)
	}

	// Live: a follow-up's events arrive on the open stream.
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	var all []LabEvent
	waitUntil(t, "the follow-up's events stored", func() bool {
		all = rig.storedSeqs(t, c.ID)
		return len(all) > len(backlog) && all[len(all)-1].Kind == "turn_completed"
	})
	for _, w := range all[len(backlog):] {
		read(w)
	}

	if rec := rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, c.ID), ""); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d: %s", rec.Code, rec.Body)
	}
	for {
		f := s.nextEvent(t, "end")
		if f.event == "end" {
			if !strings.Contains(f.data, `"stopped"`) {
				t.Errorf("end data = %s, want status stopped", f.data)
			}
			break
		}
		// Events the stop itself stored come before the end.
		read(LabEvent{})
	}
	select {
	case _, ok := <-s.frames:
		if ok {
			t.Error("a frame after end")
		}
	case <-time.After(loadFactor * 5 * time.Second):
		t.Error("the stream stayed open after end")
	}
	waitUntil(t, "subscription released", func() bool { return rig.api.runner.broker.count() == 0 })
}

// TestStreamLastEventIDResumes: Last-Event-ID resumes after that seq, and
// wins over after_seq.
func TestStreamLastEventIDResumes(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	id, cid := rig.seededSession(t, 5)
	rig.setStatus(cid, SessionStopped)

	s := rig.openStream(t, srv, rig.project, id, "?after_seq=0", map[string]string{"Last-Event-ID": "3"})
	if f := s.nextEvent(t, "first"); f.id != "4" {
		t.Errorf("first id = %q, want 4", f.id)
	}
	if f := s.nextEvent(t, "second"); f.id != "5" {
		t.Errorf("second id = %q, want 5", f.id)
	}
	if f := s.nextEvent(t, "end"); f.event != "end" {
		t.Errorf("frame = %+v, want end", f)
	}

	s = rig.openStream(t, srv, rig.project, id, "?after_seq=4", nil)
	if f := s.nextEvent(t, "after_seq"); f.id != "5" {
		t.Errorf("after_seq 4 first id = %q, want 5", f.id)
	}

	bad := rig.openStream(t, srv, rig.project, id, "", map[string]string{"Last-Event-ID": "abc"})
	if bad.resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad Last-Event-ID = %d, want 400", bad.resp.StatusCode)
	}
}

// TestStreamPermissions: the stream needs AgentMessages: Read in the project
// (403), a session of another project is a 404, and a project token with
// the permission streams.
func TestStreamPermissions(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)

	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate))
	if s := rig.openStream(t, srv, rig.project, c.ID, "", nil); s.resp.StatusCode != http.StatusForbidden {
		t.Errorf("without AgentMessages: Read = %d, want 403", s.resp.StatusCode)
	}
	rig.authz.set(grantsIn(rig.other, msgRead))
	if s := rig.openStream(t, srv, rig.project, c.ID, "", nil); s.resp.StatusCode != http.StatusForbidden {
		t.Errorf("with grants in another project = %d, want 403", s.resp.StatusCode)
	}
	all := grantsIn(rig.project, msgRead)
	for k := range grantsIn(rig.other, msgRead) {
		all[k] = true
	}
	rig.authz.set(all)
	if s := rig.openStream(t, srv, rig.other, c.ID, "", nil); s.resp.StatusCode != http.StatusNotFound {
		t.Errorf("session in another project = %d, want 404", s.resp.StatusCode)
	}

	// A project token's default role reads only the sessions it
	// created (ReadOwn), as for GET .../events.
	auth := "Bearer " + rig.mint(t, rig.project, "streamer")
	open := func(id string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+convPath(ConversationEventsStreamPath, rig.project, id), nil)
		req.Header.Set("Authorization", auth)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		resp, err := srv.Client().Do(req.WithContext(ctx))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		line, _ := bufio.NewReader(resp.Body).ReadString('\n')
		return resp.StatusCode, line
	}
	if code, _ := open(c.ID); code != http.StatusNotFound {
		t.Errorf("token streaming another's session = %d, want 404", code)
	}
	rec := rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "mine"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create with token = %d: %s", rec.Code, rec.Body)
	}
	var created ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &created.Body); err != nil {
		t.Fatal(err)
	}
	if code, line := open(created.Body.Conversation.ID); code != http.StatusOK || !strings.HasPrefix(line, "retry:") {
		t.Errorf("token streaming its own = %d %q, want 200 retry preamble", code, line)
	}
}

// TestStreamBoundaryNoGapNoDuplicate: an event stored right after the
// backlog was read (the hook) is not missed, because the stream subscribed
// before it read. The poll is an hour, so only the wake-up can deliver it.
func TestStreamBoundaryNoGapNoDuplicate(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	rig.api.streamPoll = time.Hour
	id, cid := rig.seededSession(t, 3)
	hooked := make(chan struct{}, 1)
	rig.api.streamAfterBacklog = func() {
		select {
		case hooked <- struct{}{}:
		default:
			return
		}
		rig.appendEvent(cid, 4)
		rig.api.runner.broker.notify(id)
	}
	s := rig.openStream(t, srv, rig.project, id, "", nil)
	for want := 1; want <= 4; want++ {
		if f := s.nextEvent(t, fmt.Sprintf("event %d", want)); f.id != strconv.Itoa(want) {
			t.Fatalf("id = %q, want %d", f.id, want)
		}
	}
	// A later store and a stop end it, with nothing repeated.
	rig.appendEvent(cid, 5)
	rig.setStatus(cid, SessionStopped)
	rig.api.runner.broker.notify(id)
	if f := s.nextEvent(t, "event 5"); f.id != "5" {
		t.Fatalf("id = %q, want 5", f.id)
	}
	if f := s.nextEvent(t, "end"); f.event != "end" {
		t.Fatalf("frame = %+v, want end", f)
	}
}

// TestStreamDropsRowsAtOrBeforeTheCursor: a store that returns rows already
// sent does not make the stream send them twice.
func TestStreamDropsRowsAtOrBeforeTheCursor(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	rig.db.mu.Lock()
	rig.db.eventOverlap = 2
	rig.db.mu.Unlock()
	rig.api.streamPoll = 10 * time.Millisecond
	id, cid := rig.seededSession(t, 4)
	s := rig.openStream(t, srv, rig.project, id, "", nil)
	for want := 1; want <= 4; want++ {
		if f := s.nextEvent(t, "event"); f.id != strconv.Itoa(want) {
			t.Fatalf("id = %q, want %d", f.id, want)
		}
	}
	time.Sleep(100 * time.Millisecond) // several polls, each overlapping
	rig.appendEvent(cid, 5)
	rig.setStatus(cid, SessionStopped)
	rig.api.runner.broker.notify(id)
	if f := s.nextEvent(t, "event 5"); f.id != "5" {
		t.Fatalf("id = %q, want 5 (a duplicate was sent)", f.id)
	}
	if f := s.nextEvent(t, "end"); f.event != "end" {
		t.Fatalf("frame = %+v, want end", f)
	}
}

// TestStreamPollsWithoutWakeUp: a run on another server never notifies this
// one; the poll finds its events.
func TestStreamPollsWithoutWakeUp(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	rig.api.streamPoll = 10 * time.Millisecond
	id, cid := rig.seededSession(t, 1)
	s := rig.openStream(t, srv, rig.project, id, "", nil)
	s.nextEvent(t, "event 1")
	rig.appendEvent(cid, 2)
	if f := s.nextEvent(t, "event 2"); f.id != "2" {
		t.Fatalf("id = %q", f.id)
	}
}

// TestStreamDisconnectFreesSubscription: closing the client removes the
// subscription, releases the per-user slot and leaves no goroutine behind.
func TestStreamDisconnectFreesSubscription(t *testing.T) {
	// Serial: counts process-wide goroutines.
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	id, _ := rig.seededSession(t, 1)
	before := runtime.NumGoroutine()
	var streams []*sseStream
	for i := 0; i < 5; i++ {
		s := rig.openStream(t, srv, rig.project, id, "", nil)
		s.nextEvent(t, "event 1")
		streams = append(streams, s)
	}
	if n := rig.api.runner.broker.count(); n != 5 {
		t.Fatalf("subscriptions = %d, want 5", n)
	}
	for _, s := range streams {
		s.close()
	}
	b := rig.api.runner.broker
	waitUntil(t, "subscriptions and slots freed", func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return len(b.subs) == 0 && len(b.actors) == 0
	})
	srv.CloseClientConnections()
	waitUntil(t, "goroutines back to the baseline", func() bool { return runtime.NumGoroutine() <= before+2 })
}

// TestStreamHeartbeat: a quiet stream writes a keep-alive comment.
func TestStreamHeartbeat(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	rig.api.streamHeartbeat = 20 * time.Millisecond
	rig.api.streamPoll = time.Hour
	id, _ := rig.seededSession(t, 1)
	s := rig.openStream(t, srv, rig.project, id, "", nil)
	s.nextEvent(t, "event 1")
	beats := 0
	for beats < 2 {
		f := s.next(t, "keep-alive")
		if f.comment == "keep-alive" {
			beats++
		}
	}
}

// TestStreamCapPerUser: a user over the cap gets 429, and a slot freed by a
// closed stream is usable again.
func TestStreamCapPerUser(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	rig.api.streamsPerActor = 2
	id, _ := rig.seededSession(t, 1)
	a := rig.openStream(t, srv, rig.project, id, "", nil)
	b := rig.openStream(t, srv, rig.project, id, "", nil)
	a.nextEvent(t, "a")
	b.nextEvent(t, "b")
	if c := rig.openStream(t, srv, rig.project, id, "", nil); c.resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third stream = %d, want 429", c.resp.StatusCode)
	}
	a.close()
	waitUntil(t, "slot freed", func() bool {
		c := rig.openStream(t, srv, rig.project, id, "", nil)
		ok := c.resp.StatusCode == http.StatusOK
		c.close()
		return ok
	})
}

// TestStreamPagesALargeBacklog: a backlog longer than a page is sent whole,
// in order.
func TestStreamPagesALargeBacklog(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	n := streamPage*2 + 7
	id, cid := rig.seededSession(t, n)
	rig.setStatus(cid, SessionStopped)
	s := rig.openStream(t, srv, rig.project, id, "", nil)
	for want := 1; want <= n; want++ {
		if f := s.nextEvent(t, "event"); f.id != strconv.Itoa(want) {
			t.Fatalf("id = %q, want %d", f.id, want)
		}
	}
	if f := s.nextEvent(t, "end"); f.event != "end" {
		t.Fatalf("frame = %+v, want end", f)
	}
}

// TestStreamBatchesAtTheByteBudget (IMM-2409): a flush stops before the event
// that would pass eventsPageBudget, holds at least one, and the rest follows
// from the last seq sent, so every event arrives once and in order.
func TestStreamBatchesAtTheByteBudget(t *testing.T) {
	// Serial: sets the package variable eventsPageBudget.
	old := eventsPageBudget
	t.Cleanup(func() { eventsPageBudget = old })
	run := func(t *testing.T, budget func(rig *convAPIRig, cid pgtype.UUID) int, n int) int {
		rig := newConvAPIRig(t, nil)
		srv := streamServer(t, rig)
		id, cid := rig.seededSession(t, n)
		rig.setStatus(cid, SessionStopped)
		eventsPageBudget = budget(rig, cid)
		s := rig.openStream(t, srv, rig.project, id, "", nil)
		for want := 1; want <= n; want++ {
			if f := s.nextEvent(t, "event"); f.id != strconv.Itoa(want) {
				t.Fatalf("id = %q, want %d", f.id, want)
			}
		}
		if f := s.nextEvent(t, "end"); f.event != "end" {
			t.Fatalf("frame = %+v, want end", f)
		}
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		return rig.db.listCalls
	}
	// A budget below one event still sends one per batch and loses none,
	// across the page boundary too.
	run(t, func(*convAPIRig, pgtype.UUID) int { return 1 }, streamPage+3)
	// A budget of exactly two events batches by two: ceil(7/2) = 4 reads
	// carry the events, so a batch of one (>= instead of >) takes 7.
	calls := run(t, func(rig *convAPIRig, cid pgtype.UUID) int {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		ev := rig.db.events[cid]
		return len(ev[0].Event) + len(ev[1].Event) + 2*eventEnvelopeBytes
	}, 7)
	if calls < 4 || calls > 5 {
		t.Errorf("list reads = %d, want 4 batches of two (plus at most one closing read)", calls)
	}
}

// TestStreamEndDrainsEventsStoredAfterTheLastRead: an event stored, and the
// session stopped, just after the stream read its backlog is still sent
// before the end, because liveness is decided before the read.
func TestStreamEndDrainsEventsStoredAfterTheLastRead(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	rig.api.streamPoll = time.Hour
	id, cid := rig.seededSession(t, 3)
	rig.db.mu.Lock()
	rig.db.afterList = func() {
		rig.appendEvent(cid, 4)
		rig.setStatus(cid, SessionStopped)
		rig.api.runner.broker.notify(id)
	}
	rig.db.mu.Unlock()
	s := rig.openStream(t, srv, rig.project, id, "", nil)
	for want := 1; want <= 4; want++ {
		if f := s.nextEvent(t, "event"); f.id != strconv.Itoa(want) {
			t.Fatalf("id = %q, want %d", f.id, want)
		}
	}
	if f := s.nextEvent(t, "end"); f.event != "end" {
		t.Fatalf("frame = %+v, want end", f)
	}
}

// expectErrorFrame reads frames until the error event and returns its data,
// then requires the stream to close.
func (s *sseStream) expectErrorFrame(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(loadFactor * 3 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatal("no error event: the stream was not ended")
		}
		f := s.next(t, "error event")
		if f.event == "error" {
			select {
			case _, ok := <-s.frames:
				if ok {
					t.Error("a frame after the error event")
				}
			case <-time.After(loadFactor * 5 * time.Second):
				t.Error("the stream stayed open after the error event")
			}
			return f.data
		}
	}
}

// TestStreamReauthorizesOnHeartbeat: a stream ends with a non-retry
// unauthorized error when, mid-stream, its project token is revoked, its
// session is signed out, or the role binding it reads with is removed; and a
// stream that is still authorized goes on.
func TestStreamReauthorizesOnHeartbeat(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	rig.api.streamHeartbeat = 20 * time.Millisecond
	rig.api.streamPoll = time.Hour
	id, _ := rig.seededSession(t, 1)

	// Still authorized: several beats pass and the stream stays open.
	ok := rig.openStream(t, srv, rig.project, id, "", nil)
	ok.nextEvent(t, "event 1")
	for beats := 0; beats < 3; {
		f := ok.next(t, "keep-alive")
		if f.comment == "keep-alive" {
			beats++
		} else if f.event == "error" {
			t.Fatalf("an authorized stream got %+v", f)
		}
	}
	ok.close()

	// Role binding removed.
	s := rig.openStream(t, srv, rig.project, id, "", nil)
	s.nextEvent(t, "event 1")
	rig.authz.set(grantsIn(rig.project, convRead))
	if got := s.expectErrorFrame(t); got != `{"reason":"unauthorized","retry":false}` {
		t.Errorf("binding removed: error = %s", got)
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, reqPatch))

	// Session signed out.
	s = rig.openStream(t, srv, rig.project, id, "", nil)
	s.nextEvent(t, "event 1")
	if err := rig.sessions.Delete(context.Background(), testSessionID); err != nil {
		t.Fatal(err)
	}
	if got := s.expectErrorFrame(t); got != `{"reason":"unauthorized","retry":false}` {
		t.Errorf("signed out: error = %s", got)
	}
	rig.sessions.data[testSessionID] = map[string]string{sessionSub: testSub, sessionName: "Test User", sessionEmail: "test@example.com"}

	// Token revoked: the token streams its own session.
	secret := rig.mint(t, rig.project, "revokee")
	auth := "Bearer " + secret
	rec := rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "mine"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create with token = %d: %s", rec.Code, rec.Body)
	}
	var created ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &created.Body); err != nil {
		t.Fatal(err)
	}
	ts := rig.openStream(t, srv, rig.project, created.Body.Conversation.ID, "", map[string]string{"Authorization": auth})
	if ts.resp.StatusCode != http.StatusOK {
		t.Fatalf("token stream = %d", ts.resp.StatusCode)
	}
	ts.nextEvent(t, "first token event")
	rig.tokens.edit(secret, func(r *sqlc.ProjectToken) {
		r.RevokedAt = pgtype.Timestamptz{Time: time.Now().Add(-time.Second), Valid: true}
	})
	if got := ts.expectErrorFrame(t); got != `{"reason":"unauthorized","retry":false}` {
		t.Errorf("token revoked: error = %s", got)
	}
}

// TestStreamEndsOnServerShutdown: cancelling the runner's base context (the
// serve context's child) ends open streams at once with a retry-able
// shutdown error, though the HTTP server never cancels a request's context.
func TestStreamEndsOnServerShutdown(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	rig.api.streamPoll = time.Hour
	id, _ := rig.seededSession(t, 1)
	s := rig.openStream(t, srv, rig.project, id, "", nil)
	s.nextEvent(t, "event 1")
	rig.stop()
	if got := s.expectErrorFrame(t); got != `{"reason":"shutdown","retry":true}` {
		t.Errorf("error = %s", got)
	}
	waitUntil(t, "subscription released", func() bool { return rig.api.runner.broker.count() == 0 })
}

// TestStreamSkipsAPoisonRow: a stored event whose JSON does not decode is
// skipped with a placeholder frame carrying its seq, and the stream goes on
// to the events after it instead of ending (which would loop a reconnecting
// client on the same row). The poison row is the LAST row at first, so a
// cursor left before it would send the placeholder again on the next wake.
func TestStreamSkipsAPoisonRow(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	rig.api.streamPoll = time.Hour
	id, cid := rig.seededSession(t, 1)
	rig.db.mu.Lock()
	rig.db.events[cid] = append(rig.db.events[cid], sqlc.SessionEvent{
		SessionID: cid, Seq: 2, ReceivedAt: pgtype.Timestamptz{Time: time.Unix(2, 0).UTC(), Valid: true}, Kind: "message", Event: []byte("{not json"),
	})
	rig.db.mu.Unlock()
	s := rig.openStream(t, srv, rig.project, id, "", nil)
	if f := s.nextEvent(t, "event 1"); f.id != "1" {
		t.Fatalf("id = %q", f.id)
	}
	f := s.nextEvent(t, "placeholder")
	if f.id != "2" || f.event != "skipped" || f.data != `{"seq":2,"reason":"undecodable"}` {
		t.Fatalf("placeholder = %+v", f)
	}
	rig.api.runner.broker.notify(id) // a wake with nothing new
	rig.appendEvent(cid, 3)
	rig.setStatus(cid, SessionStopped)
	rig.api.runner.broker.notify(id)
	if f := s.nextEvent(t, "event 3"); f.id != "3" || f.event != "" {
		t.Fatalf("after the poison row = %+v (the placeholder was repeated?)", f)
	}
	if f := s.nextEvent(t, "end"); f.event != "end" {
		t.Fatalf("frame = %+v, want end", f)
	}
}

// TestStreamBoundsAnAuthStoreOutage: re-authorizations that meet a store
// outage (5xx) are no verdict, so the stream goes on, but only while they are
// not streamRecheckFailures in a row; a success resets the count, and the
// fourth in a row ends the stream with a retry-able unauthorized error.
func TestStreamBoundsAnAuthStoreOutage(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	rig.api.streamHeartbeat = 20 * time.Millisecond
	rig.api.streamPoll = time.Hour
	id, _ := rig.seededSession(t, 1)
	s := rig.openStream(t, srv, rig.project, id, "", nil)
	s.nextEvent(t, "event 1")
	getsNow := func() int {
		rig.sessions.mu.Lock()
		defer rig.sessions.mu.Unlock()
		return rig.sessions.gets
	}
	// Three failures in a row, then success: the stream goes on.
	rig.sessions.mu.Lock()
	rig.sessions.failGets = streamRecheckFailures - 1
	rig.sessions.mu.Unlock()
	waitUntil(t, "the outage is consumed", func() bool {
		rig.sessions.mu.Lock()
		defer rig.sessions.mu.Unlock()
		return rig.sessions.failGets == 0
	})
	g := getsNow()
	waitUntil(t, "a successful re-check after the outage", func() bool { return getsNow() > g+1 })
	// Again three: the success in between reset the count, so still open.
	rig.sessions.mu.Lock()
	rig.sessions.failGets = streamRecheckFailures - 1
	rig.sessions.mu.Unlock()
	waitUntil(t, "the second outage is consumed", func() bool {
		rig.sessions.mu.Lock()
		defer rig.sessions.mu.Unlock()
		return rig.sessions.failGets == 0
	})
	g = getsNow()
	waitUntil(t, "a successful re-check", func() bool { return getsNow() > g+1 })
	// Four in a row end it.
	rig.sessions.mu.Lock()
	rig.sessions.failGets = streamRecheckFailures
	rig.sessions.mu.Unlock()
	if got := s.expectErrorFrame(t); got != `{"reason":"unauthorized","retry":true}` {
		t.Errorf("error = %s", got)
	}
}

// TestStreamRechecksUnderConstantEventFlow: events arriving much faster than
// the heartbeat must not starve the re-authorization.
func TestStreamRechecksUnderConstantEventFlow(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	rig.api.streamHeartbeat = 100 * time.Millisecond
	rig.api.streamPoll = time.Hour
	id, cid := rig.seededSession(t, 1)
	s := rig.openStream(t, srv, rig.project, id, "", nil)
	s.nextEvent(t, "event 1")
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for seq := int64(2); ; seq++ {
			select {
			case <-done:
				return
			case <-time.After(2 * time.Millisecond):
			}
			rig.appendEvent(cid, seq)
			rig.api.runner.broker.notify(id)
		}
	}()
	// Revoke only once the flow is demonstrably constant: a count of events
	// received, not a wall-clock sleep, so a loaded runner cannot revoke early.
	const flowing = 20
	events := 0
	flowDeadline := time.Now().Add(loadFactor * 10 * time.Second)
	for events < flowing {
		if time.Now().After(flowDeadline) {
			t.Fatalf("only %d events flowed before revoking: the test did not run under constant flow", events)
		}
		if f := s.next(t, "frame"); f.id != "" {
			events++
		}
	}
	rig.authz.set(grantsIn(rig.project, convRead))
	deadline := time.Now().Add(loadFactor * 3 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatalf("no unauthorized error in 3s of constant event flow (%d events received)", events)
		}
		f := s.next(t, "frame")
		if f.event == "error" {
			if f.data != `{"reason":"unauthorized","retry":false}` {
				t.Fatalf("error = %s", f.data)
			}
			return
		}
		if f.id != "" {
			events++
		}
	}
}

// TestStreamReauthIsReadOnly: the replay reads the session store and records
// no token use, so an open stream keeps neither alive.
func TestStreamReauthIsReadOnly(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	srv := streamServer(t, rig)
	rig.api.streamHeartbeat = 20 * time.Millisecond
	rig.api.streamPoll = time.Hour

	// Session: only Gets reach the store.
	id, _ := rig.seededSession(t, 1)
	s := rig.openStream(t, srv, rig.project, id, "", nil)
	s.nextEvent(t, "event 1")
	rig.sessions.mu.Lock()
	g0 := rig.sessions.gets
	rig.sessions.mu.Unlock()
	waitUntil(t, "re-checks", func() bool {
		rig.sessions.mu.Lock()
		defer rig.sessions.mu.Unlock()
		return rig.sessions.gets >= g0+4
	})
	rig.sessions.mu.Lock()
	writes := rig.sessions.writes
	rig.sessions.mu.Unlock()
	if writes != 0 {
		t.Errorf("the session store was written %d times by an open stream", writes)
	}

	// Token: a use older than the touch interval is recorded by the opening
	// request, and by no re-check.
	secret := rig.mint(t, rig.project, "ro")
	auth := "Bearer " + secret
	rec := rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "mine"))
	var created ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &created.Body); err != nil || rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %v", rec.Code, err)
	}
	stale := func() {
		rig.tokens.edit(secret, func(r *sqlc.ProjectToken) {
			r.LastUsedAt = pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true}
		})
	}
	stale()
	ts := rig.openStream(t, srv, rig.project, created.Body.Conversation.ID, "", map[string]string{"Authorization": auth})
	ts.nextEvent(t, "first token event")
	touched := rig.tokens.touchCount()
	stale() // every re-check would now find a stale use and touch it
	looked := rig.tokens.lookupCount()
	waitUntil(t, "token re-checks", func() bool { return rig.tokens.lookupCount() >= looked+4 })
	if n := rig.tokens.touchCount(); n != touched {
		t.Errorf("token touched %d times by re-checks, want 0", n-touched)
	}
}
