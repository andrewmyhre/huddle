package client

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"
)

// seqsOf are the Seq of each Any call.
func seqsOf(calls []handlerCall) []int64 {
	var out []int64
	for _, c := range calls {
		if e, ok := c.arg.(Event); ok {
			out = append(out, e.Seq)
		}
	}
	return out
}

func anyOnly(seqs *[]int64) Handlers {
	return Handlers{Any: func(e Event) error { *seqs = append(*seqs, e.Seq); return nil }}
}

// TestWatchSkipsUnsetHandlers: with only Message set, only messages reach
// it, and an event of a kind with no handler is not even decoded: its
// payload is not an object, and Watch still ends cleanly.
func TestWatchSkipsUnsetHandlers(t *testing.T) {
	s := &watchServer{statuses: []string{"stopped"}, events: []string{
		heartbeat(t, 1),
		message(t, 2, "main", "one"),
		`{"seq":3,"received_at":"2026-11-12T09:30:03Z","kind":"tool_started","event":{"agent_event":{"agent_id":"main","seq":"3","tool_started":"not an object"}}}`,
		message(t, 4, "main", "two"),
	}}
	c := s.client(t)
	var texts []string
	err := c.Watch(boundedCtx(t), testProject, testConv, Handlers{Message: func(m Message) error {
		texts = append(texts, m.Text)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(texts, []string{"one", "two"}) {
		t.Errorf("messages %v, want one, two", texts)
	}
}

// TestWatchDecodeErrorSurfaces: the same malformed event with its handler
// set is an error naming its kind and seq, and nothing after it is
// delivered.
func TestWatchDecodeErrorSurfaces(t *testing.T) {
	s := &watchServer{statuses: []string{"stopped"}, events: []string{
		`{"seq":3,"received_at":"2026-11-12T09:30:03Z","kind":"tool_started","event":{"agent_event":{"agent_id":"main","seq":"3","tool_started":"not an object"}}}`,
		message(t, 4, "main", "two"),
	}}
	c := s.client(t)
	var seqs []int64
	h := anyOnly(&seqs)
	h.ToolStarted = func(ToolStarted) error { return nil }
	err := c.Watch(boundedCtx(t), testProject, testConv, h)
	if err == nil || err.Error() != `decode the tool_started event at seq 3: json: cannot unmarshal string into Go value of type client.ToolStarted` {
		t.Errorf("err = %v, want the tool_started decode error at seq 3", err)
	}
	if len(seqs) != 0 {
		t.Errorf("delivered %v after a decode error", seqs)
	}
}

// TestWatchHandlerErrorStops: a handler's error is Watch's, at once: the
// kind's handler erring skips Any for that event and every later event.
// StopWatch stops it with nil.
func TestWatchHandlerErrorStops(t *testing.T) {
	boom := errors.New("boom")
	events := func() []string {
		return []string{message(t, 1, "main", "a"), message(t, 2, "main", "stop"), message(t, 3, "main", "c")}
	}
	for _, tc := range []struct {
		name    string
		ret     error
		wantErr error
	}{{"an error", boom, boom}, {"StopWatch", StopWatch, nil}} {
		t.Run(tc.name, func(t *testing.T) {
			s := &watchServer{events: events()} // running: only the handler can end it
			c := s.client(t)
			var seqs []int64
			h := anyOnly(&seqs)
			h.Message = func(m Message) error {
				if m.Text == "stop" {
					return tc.ret
				}
				return nil
			}
			err := c.Watch(boundedCtx(t), testProject, testConv, h)
			if err != tc.wantErr {
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}
			if !reflect.DeepEqual(seqs, []int64{1}) {
				t.Errorf("Any saw %v, want only 1", seqs)
			}
		})
	}
	// Any's own error ends it the same way.
	s := &watchServer{events: events()}
	c := s.client(t)
	n := 0
	err := c.Watch(boundedCtx(t), testProject, testConv, Handlers{Any: func(Event) error {
		n++
		return boom
	}})
	if !errors.Is(err, boom) || n != 1 {
		t.Errorf("Any erring: err %v after %d calls, want boom after 1", err, n)
	}
}

// TestWatchEndsWithTheSession: stopped, failed and interrupted end Watch
// with nil once every event is delivered, including one stored after the
// status was read (the final read). Idle and running do not end it.
func TestWatchEndsWithTheSession(t *testing.T) {
	for _, status := range []string{"stopped", "failed", "interrupted"} {
		t.Run(status, func(t *testing.T) {
			// Events call 0 sees one event, call 1 none (caught up: the
			// status is read), call 2 the late one.
			s := &watchServer{statuses: []string{status}, visible: []int{1, 1, 2},
				events: []string{message(t, 1, "main", "a"), heartbeat(t, 2)}}
			c := s.client(t)
			var seqs []int64
			if err := c.Watch(boundedCtx(t), testProject, testConv, anyOnly(&seqs)); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(seqs, []int64{1, 2}) {
				t.Errorf("delivered %v, want 1 and the late 2", seqs)
			}
		})
	}
	for _, status := range []string{"idle", "running"} {
		t.Run(status, func(t *testing.T) {
			s := &watchServer{statuses: []string{status}, events: []string{message(t, 1, "main", "a")}}
			c := s.client(t)
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			var seqs []int64
			err := c.Watch(ctx, testProject, testConv, anyOnly(&seqs))
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v, want it to run until ctx's deadline", err)
			}
			if _, sessions := s.counts(); sessions < 2 {
				t.Errorf("%d status reads, want it to keep polling", sessions)
			}
			if !reflect.DeepEqual(seqs, []int64{1}) {
				t.Errorf("delivered %v, want 1", seqs)
			}
		})
	}
}

// TestWatchStatusReadsAreThrottled: while caught up, the status is read
// at most every watchStatusEvery, not on every poll.
func TestWatchStatusReadsAreThrottled(t *testing.T) {
	s := &watchServer{}
	c := s.client(t)
	watchStatusEvery = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	_ = c.Watch(ctx, testProject, testConv, Handlers{})
	events, sessions := s.counts()
	if sessions != 1 || events < 5 {
		t.Errorf("%d events polls and %d status reads, want many polls and 1 read", events, sessions)
	}
}

// TestWatchRetriesTransientErrors: a 503 from the events and a 502 from
// the status read are retried, and the watch goes on to the end.
func TestWatchRetriesTransientErrors(t *testing.T) {
	s := &watchServer{statuses: []string{"stopped"}, eventErrs: []int{503, 0, 504}, sessionErrs: []int{502},
		events: []string{message(t, 1, "main", "a")}}
	c := s.client(t)
	var seqs []int64
	if err := c.Watch(boundedCtx(t), testProject, testConv, anyOnly(&seqs)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seqs, []int64{1}) {
		t.Errorf("delivered %v, want 1", seqs)
	}
}

// TestWatchReturnsAPIErrors: a 404 is returned at once as the
// *APIError; a transient error outlasting the budget is returned too.
func TestWatchReturnsAPIErrors(t *testing.T) {
	s := &watchServer{eventErrs: []int{404}}
	c := s.client(t)
	err := c.Watch(boundedCtx(t), testProject, testConv, Handlers{})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Fatalf("err = %v, want the 404", err)
	}
	if events, _ := s.counts(); events != 1 {
		t.Errorf("%d polls, want 1: a 404 is not retried", events)
	}

	s = &watchServer{sessionErrs: []int{503, 503, 503, 503, 503, 503, 503, 503, 503, 503, 503, 503, 503, 503, 503, 503, 503, 503, 503, 503}}
	c = s.client(t)
	replyRetryBudget = 10 * time.Millisecond
	err = c.Watch(boundedCtx(t), testProject, testConv, Handlers{})
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable {
		t.Errorf("err = %v, want the 503 once the budget is spent", err)
	}
}

// TestWatchCtxCancel: cancelling ctx from a handler ends Watch with ctx's
// error, before the next poll delivers anything.
func TestWatchCtxCancel(t *testing.T) {
	s := &watchServer{visible: []int{1, 2}, events: []string{message(t, 1, "main", "a"), message(t, 2, "main", "b")}}
	c := s.client(t)
	ctx, cancel := context.WithCancel(boundedCtx(t))
	var seqs []int64
	err := c.Watch(ctx, testProject, testConv, Handlers{Any: func(e Event) error {
		seqs = append(seqs, e.Seq)
		cancel()
		return nil
	}})
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(seqs, []int64{1}) {
		t.Errorf("err %v, delivered %v; want Canceled after 1", err, seqs)
	}
}

// TestWatchAfterSeq: AfterSeq delivers only the later events, each once,
// even from a server that re-sends the event at after_seq and pages two
// at a time; a sub-agent started before AfterSeq still has its parent.
func TestWatchAfterSeq(t *testing.T) {
	s := &watchServer{statuses: []string{"stopped"}, overlap: true, pageSize: 2, events: []string{
		agentStarted(t, 1, "main", ""),
		agentStarted(t, 2, "sub-1", "main"),
		message(t, 3, "main", "before"),
		message(t, 4, "sub-1", "after"),
		message(t, 5, "main", "last"),
	}}
	c := s.client(t)
	var seqs []int64
	var parents []string
	h := anyOnly(&seqs)
	h.Message = func(m Message) error { parents = append(parents, m.AgentID+"<"+m.ParentAgentID); return nil }
	if err := c.Watch(boundedCtx(t), testProject, testConv, h, AfterSeq(3)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seqs, []int64{4, 5}) {
		t.Errorf("delivered %v, want 4 and 5", seqs)
	}
	if !reflect.DeepEqual(parents, []string{"sub-1<main", "main<"}) {
		t.Errorf("parents %v, want sub-1's parent main and main's none", parents)
	}
}

// TestWatchNoDuplicates: from the start, an overlapping server's re-sent
// events are each delivered once.
func TestWatchNoDuplicates(t *testing.T) {
	s := &watchServer{statuses: []string{"stopped"}, overlap: true, pageSize: 2,
		events: []string{heartbeat(t, 1), heartbeat(t, 2), heartbeat(t, 3)}}
	c := s.client(t)
	var seqs []int64
	errDup := errors.New("duplicate")
	err := c.Watch(boundedCtx(t), testProject, testConv, Handlers{Any: func(e Event) error {
		for _, seen := range seqs {
			if seen == e.Seq {
				return errDup
			}
		}
		seqs = append(seqs, e.Seq)
		return nil
	}})
	if err != nil {
		t.Fatalf("err = %v after %v", err, seqs)
	}
	if !reflect.DeepEqual(seqs, []int64{1, 2, 3}) {
		t.Errorf("delivered %v, want 1, 2, 3 once each", seqs)
	}
}
