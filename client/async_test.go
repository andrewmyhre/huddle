package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"sync"
	"testing"
	"time"
)

// watcherGoroutines is how many goroutines are running a Watcher's watch,
// found by its function in every goroutine's stack, as goleak does, with
// the standard library only.
func watcherGoroutines() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return bytes.Count(buf[:n], []byte("client.startWatcher.func1("))
		}
		buf = make([]byte, 2*len(buf))
	}
}

// noWatcherLeft fails t unless every Watcher goroutine has exited within
// a second (each closes Done just before it returns).
func noWatcherLeft(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for watcherGoroutines() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d watcher goroutine(s) still running", watcherGoroutines())
		}
		time.Sleep(time.Millisecond)
	}
}

// waitWatcher waits for w to end, or fails t.
func waitWatcher(t *testing.T, w *Watcher) {
	t.Helper()
	select {
	case <-w.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the watcher did not end")
	}
}

// sameError fails t unless got and want are the same error to a caller:
// the same type and text, or both nil.
func sameError(t *testing.T, what string, got, want error) {
	t.Helper()
	if reflect.TypeOf(got) != reflect.TypeOf(want) || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s: async %T %v, blocking %T %v", what, got, got, want, want)
	}
}

var errHandler = errors.New("handler failed")

// TestWatchAsyncEndsAsWatch: for each way a watch ends on its own, the
// Watcher's Err after Done is what the blocking call returns, run against
// a server of its own in the same state; and no watcher goroutine is left.
func TestWatchAsyncEndsAsWatch(t *testing.T) {
	type asyncCase struct {
		server func(t *testing.T) *watchServer
		h      Handlers
		// call runs the blocking form, async the Watcher form.
		call  func(c *Client, ctx context.Context, h Handlers) error
		async func(c *Client, ctx context.Context, h Handlers) *Watcher
	}
	cases := map[string]asyncCase{}
	session := func(c *Client, ctx context.Context, h Handlers) error {
		return c.Watch(ctx, testProject, testConv, h)
	}
	sessionAsync := func(c *Client, ctx context.Context, h Handlers) *Watcher {
		return c.WatchAsync(ctx, testProject, testConv, h)
	}
	resp := func(c *Client, ctx context.Context, h Handlers) error { return replyTo(c, "p2", false).Watch(ctx, h) }
	respAsync := func(c *Client, ctx context.Context, h Handlers) *Watcher {
		return replyTo(c, "p2", false).WatchAsync(ctx, h)
	}
	stopped := func(t *testing.T) *watchServer {
		return &watchServer{statuses: []string{"stopped"}, events: []string{heartbeat(t, 1), heartbeat(t, 2)}}
	}
	add := func(name string, server func(t *testing.T) *watchServer, h Handlers, call func(*Client, context.Context, Handlers) error, async func(*Client, context.Context, Handlers) *Watcher) {
		cases[name] = asyncCase{server, h, call, async}
	}
	add("session ended", stopped, Handlers{}, session, sessionAsync)
	add("handler error", stopped, Handlers{Heartbeat: func(Heartbeat) error { return errHandler }}, session, sessionAsync)
	add("StopWatch", stopped, Handlers{Heartbeat: func(Heartbeat) error { return StopWatch }}, session, sessionAsync)
	add("API error", func(t *testing.T) *watchServer { return &watchServer{eventErrs: []int{404}} }, Handlers{}, session, sessionAsync)
	add("turn completed", func(t *testing.T) *watchServer { return &watchServer{events: replyEvents(t, true)} }, Handlers{}, resp, respAsync)
	add("turn failed", func(t *testing.T) *watchServer { return &watchServer{events: replyEvents(t, false)} }, Handlers{}, resp, respAsync)
	add("session ended before the turn", func(t *testing.T) *watchServer {
		return &watchServer{statuses: []string{"stopped"}, events: replyEvents(t, true)[:6],
			messages: []string{waitMsg("1", completed) + "," + waitMsg("2", "")}}
	}, Handlers{}, resp, respAsync)
	add("no client", stopped, Handlers{},
		func(_ *Client, ctx context.Context, h Handlers) error {
			return (&SendMessageResponse{SessionID: testConv, PromptID: "p2"}).Watch(ctx, h)
		},
		func(_ *Client, ctx context.Context, h Handlers) *Watcher {
			return (&SendMessageResponse{SessionID: testConv, PromptID: "p2"}).WatchAsync(ctx, h)
		})
	add("no prompt id", stopped, Handlers{},
		func(c *Client, ctx context.Context, h Handlers) error { return replyTo(c, "", false).Watch(ctx, h) },
		func(c *Client, ctx context.Context, h Handlers) *Watcher {
			return replyTo(c, "", false).WatchAsync(ctx, h)
		})

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			want := tc.call(tc.server(t).client(t), boundedCtx(t), tc.h)
			w := tc.async(tc.server(t).client(t), boundedCtx(t), tc.h)
			waitWatcher(t, w)
			sameError(t, name, w.Err(), want)
			if errors.Is(w.Err(), ErrWatchStopped) {
				t.Errorf("Err = %v, want no ErrWatchStopped without Stop", w.Err())
			}
			noWatcherLeft(t)
		})
	}
	// A positive control on the cases: the endings really differ.
	if len(cases) != 9 {
		t.Fatalf("%d cases, want 9", len(cases))
	}
}

// TestWatchAsyncCtx: the caller's ctx ending the watch gives that ctx's
// error, which is not ErrWatchStopped, so a caller can tell the two apart;
// a Stop after that changes nothing.
func TestWatchAsyncCtx(t *testing.T) {
	for name, cause := range map[string]error{"cancel": context.Canceled, "deadline": context.DeadlineExceeded} {
		t.Run(name, func(t *testing.T) {
			s := &watchServer{events: []string{heartbeat(t, 1)}}
			c := s.client(t)
			var ctx context.Context
			var cancel context.CancelFunc
			if cause == context.DeadlineExceeded {
				ctx, cancel = context.WithTimeout(context.Background(), 20*time.Millisecond)
			} else {
				ctx, cancel = context.WithCancel(context.Background())
			}
			defer cancel()
			w := c.WatchAsync(ctx, testProject, testConv, Handlers{})
			if cause == context.Canceled {
				cancel()
			}
			waitWatcher(t, w)
			if !errors.Is(w.Err(), cause) || errors.Is(w.Err(), ErrWatchStopped) {
				t.Errorf("Err = %v, want %v and not ErrWatchStopped", w.Err(), cause)
			}
			w.Stop()
			if !errors.Is(w.Err(), cause) || errors.Is(w.Err(), ErrWatchStopped) {
				t.Errorf("Err after Stop = %v, want it unchanged", w.Err())
			}
			noWatcherLeft(t)
		})
	}
}

// TestWatchAsyncStop: Stop on a watch that would run for ever (a running
// session) ends it with ErrWatchStopped, which is also context.Canceled;
// Done is closed when Wait returns, and Wait returns Err; a second Stop is
// a no-op. Err is nil until then, and the goroutine is gone after.
func TestWatchAsyncStop(t *testing.T) {
	s := &watchServer{events: []string{heartbeat(t, 1), heartbeat(t, 2)}}
	c := s.client(t)
	seen := make(chan struct{}, 2)
	w := c.WatchAsync(boundedCtx(t), testProject, testConv, Handlers{Heartbeat: func(Heartbeat) error { seen <- struct{}{}; return nil }})
	<-seen
	<-seen
	if got := watcherGoroutines(); got != 1 {
		t.Fatalf("%d watcher goroutines while it runs, want 1 (the leak check's positive control)", got)
	}
	if err := w.Err(); err != nil {
		t.Errorf("Err before Done = %v, want nil", err)
	}
	select {
	case <-w.Done():
		t.Fatal("Done closed before Stop")
	default:
	}
	w.Stop()
	err := w.Wait()
	select {
	case <-w.Done():
	default:
		t.Fatal("Done not closed when Wait returned")
	}
	if !errors.Is(err, ErrWatchStopped) || !errors.Is(err, context.Canceled) || err != w.Err() {
		t.Errorf("Wait = %v, Err %v; want ErrWatchStopped, which is context.Canceled, from both", err, w.Err())
	}
	w.Stop()
	if !errors.Is(w.Err(), ErrWatchStopped) {
		t.Errorf("Err after a second Stop = %v", w.Err())
	}
	noWatcherLeft(t)
}

// TestWatchAsyncStopAtOnce: Stop straight after WatchAsync, before any
// event is read, ends it with ErrWatchStopped and delivers nothing.
func TestWatchAsyncStopAtOnce(t *testing.T) {
	for i := 0; i < 20; i++ {
		s := &watchServer{events: []string{heartbeat(t, 1)}}
		c := s.client(t)
		var mu sync.Mutex
		n := 0
		w := c.WatchAsync(boundedCtx(t), testProject, testConv, Handlers{Any: func(Event) error { mu.Lock(); n++; mu.Unlock(); return nil }})
		w.Stop()
		if err := w.Wait(); !errors.Is(err, ErrWatchStopped) {
			t.Fatalf("Wait = %v, want ErrWatchStopped", err)
		}
		mu.Lock()
		got := n
		mu.Unlock()
		if got > 1 {
			t.Fatalf("%d events delivered, want at most the one in flight", got)
		}
	}
	noWatcherLeft(t)
}

// TestWatchAsyncStopAfterTheEnd: Stop after the watch ended on its own
// returns at once and keeps its Err (nil here).
func TestWatchAsyncStopAfterTheEnd(t *testing.T) {
	s := &watchServer{statuses: []string{"stopped"}, events: []string{heartbeat(t, 1)}}
	w := s.client(t).WatchAsync(boundedCtx(t), testProject, testConv, Handlers{})
	if err := w.Wait(); err != nil {
		t.Fatalf("Wait = %v, want nil", err)
	}
	w.Stop()
	w.Stop()
	if err := w.Wait(); err != nil {
		t.Errorf("Wait after Stop = %v, want nil", err)
	}
	<-w.Done() // closed for good: a second receive does not block
	noWatcherLeft(t)
}

// TestWatchAsyncStopDuringAHandler: Stop from another goroutine while a
// handler runs returns at once, without waiting for it; Wait does wait,
// until that handler returns; and no handler runs after it.
func TestWatchAsyncStopDuringAHandler(t *testing.T) {
	s := &watchServer{events: []string{heartbeat(t, 1), heartbeat(t, 2)}}
	c := s.client(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var seqs []int64
	w := c.WatchAsync(boundedCtx(t), testProject, testConv, Handlers{Heartbeat: func(h Heartbeat) error {
		mu.Lock()
		seqs = append(seqs, h.Seq)
		mu.Unlock()
		if h.Seq == 1 {
			close(entered)
			<-release
		}
		return nil
	}})
	<-entered
	stopped := make(chan struct{})
	go func() { w.Stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("Stop waited for the running handler")
	}
	waited := make(chan error, 1)
	go func() { waited <- w.Wait() }()
	// The claim is that Wait does not return while the handler runs, so
	// the window is a fixed wait rather than a poll.
	select {
	case err := <-waited:
		t.Fatalf("Wait returned %v while the handler was still running", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	var err error
	select {
	case err = <-waited:
	case <-time.After(2 * time.Second):
		t.Fatal("Wait did not return once the handler did")
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(seqs, []int64{1}) {
		t.Errorf("delivered %v, want only seq 1: nothing after Stop", seqs)
	}
	if !errors.Is(err, ErrWatchStopped) {
		t.Errorf("Wait = %v, want ErrWatchStopped", err)
	}
	noWatcherLeft(t)
}

// TestWatchAsyncStopFromAHandler: a handler may call Stop. It returns at
// once, no later handler runs, and
// the handler's own result decides Err: nil gives ErrWatchStopped,
// StopWatch gives nil, and an error is that error.
func TestWatchAsyncStopFromAHandler(t *testing.T) {
	for name, c := range map[string]struct {
		ret  error
		want error
	}{
		"returns nil":       {nil, ErrWatchStopped},
		"returns StopWatch": {StopWatch, nil},
		"returns an error":  {errHandler, errHandler},
		// What a call cut short by the Stop returns.
		"returns a wrapped Canceled": {fmt.Errorf("lookup: %w", context.Canceled), ErrWatchStopped},
	} {
		t.Run(name, func(t *testing.T) {
			s := &watchServer{events: []string{heartbeat(t, 1), heartbeat(t, 2)}}
			cl := s.client(t)
			ready := make(chan *Watcher, 1)
			var mu sync.Mutex
			var seqs []int64
			returned := make(chan struct{})
			w := cl.WatchAsync(boundedCtx(t), testProject, testConv, Handlers{Heartbeat: func(h Heartbeat) error {
				mu.Lock()
				seqs = append(seqs, h.Seq)
				mu.Unlock()
				if h.Seq != 1 {
					return nil
				}
				me := <-ready
				me.Stop()
				close(returned)
				return c.ret
			}})
			ready <- w
			select {
			case <-returned:
			case <-time.After(2 * time.Second):
				t.Fatal("Stop from a handler did not return")
			}
			waitWatcher(t, w)
			if c.want == nil && w.Err() != nil || c.want != nil && !errors.Is(w.Err(), c.want) {
				t.Errorf("Err = %v, want %v", w.Err(), c.want)
			}
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(seqs, []int64{1}) {
				t.Errorf("delivered %v, want only seq 1", seqs)
			}
			noWatcherLeft(t)
		})
	}
}

// TestWatchAsyncErrWhileItEnds: Err read again and again from another
// goroutine while the watch ends on its own is nil until Done and then
// the result, with no data race (go test -race).
func TestWatchAsyncErrWhileItEnds(t *testing.T) {
	s := &watchServer{statuses: []string{"stopped"}, events: []string{heartbeat(t, 1), heartbeat(t, 2)}}
	w := s.client(t).WatchAsync(boundedCtx(t), testProject, testConv, Handlers{Heartbeat: func(Heartbeat) error { return errHandler }})
	for {
		err := w.Err()
		select {
		case <-w.Done():
			if !errors.Is(w.Err(), errHandler) {
				t.Errorf("Err after Done = %v, want the handler's error", w.Err())
			}
			noWatcherLeft(t)
			return
		default:
		}
		if err != nil {
			// Done was not closed when this read began, so it must be nil;
			// Done may have closed since, so check it once more.
			select {
			case <-w.Done():
			default:
				t.Fatalf("Err = %v before Done", err)
			}
		}
	}
}

// TestWatchAsyncLogsAsWatch: with a logger, a Watcher logs exactly the
// records the blocking Watch logs for the same session.
func TestWatchAsyncLogsAsWatch(t *testing.T) {
	logs := func(async bool) []string {
		l, recs := capture()
		s := &watchServer{statuses: []string{"stopped"}, opts: []Option{WithLogger(l)},
			events: []string{heartbeat(t, 1), agentStarted(t, 2, "main", ""), message(t, 3, "main", "hi")}}
		c := s.client(t)
		if async {
			w := c.WatchAsync(boundedCtx(t), testProject, testConv, Handlers{})
			waitWatcher(t, w)
			if w.Err() != nil {
				t.Fatal(w.Err())
			}
		} else if err := c.Watch(boundedCtx(t), testProject, testConv, Handlers{}); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range recs() {
			out = append(out, fmt.Sprintf("%s %s %v %v", r.level, r.msg, r.attrs["seq"], r.attrs["kind"]))
		}
		return out
	}
	want, got := logs(false), logs(true)
	if len(want) != 3 {
		t.Fatalf("blocking Watch logged %v, want 3 events (the comparison's control)", want)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("async logged %v, want %v", got, want)
	}
	noWatcherLeft(t)
}

// TestWatchReplyAsync: the structured form calls reply with the typed
// value, after the handler, and ends nil; a value of the wrong type ends
// it with a *StructuredDecodeError, as WatchReply does.
func TestWatchReplyAsync(t *testing.T) {
	events := func(value map[string]any) []string {
		return []string{agentStarted(t, 1, "main", ""), turnStarted(t, 2, "p2"), structuredCompleted(t, 3, "p2", value)}
	}
	s := &watchServer{events: events(map[string]any{"n": 7})}
	var mu sync.Mutex
	var got []counted
	w := structuredReply(s.client(t)).WatchReplyAsync(boundedCtx(t), Handlers{}, func(v counted, _ TurnCompleted) error {
		mu.Lock()
		got = append(got, v)
		mu.Unlock()
		return nil
	})
	waitWatcher(t, w)
	mu.Lock()
	if w.Err() != nil || !reflect.DeepEqual(got, []counted{{N: 7}}) {
		t.Errorf("Err %v, values %v; want nil and n 7", w.Err(), got)
	}
	mu.Unlock()

	s = &watchServer{events: events(map[string]any{"n": "seven"})}
	w = structuredReply(s.client(t)).WatchReplyAsync(boundedCtx(t), Handlers{}, func(counted, TurnCompleted) error { return nil })
	waitWatcher(t, w)
	var de *StructuredDecodeError
	if !errors.As(w.Err(), &de) {
		t.Errorf("Err = %v, want a *StructuredDecodeError", w.Err())
	}
	noWatcherLeft(t)
}

// TestWatchAsyncWait: Wait on a watch that ends on its own returns what
// Err does once Done is closed, from any number of goroutines, and returns
// at once after that.
func TestWatchAsyncWait(t *testing.T) {
	s := &watchServer{statuses: []string{"stopped"}, events: []string{heartbeat(t, 1)}}
	w := s.client(t).WatchAsync(boundedCtx(t), testProject, testConv, Handlers{Heartbeat: func(Heartbeat) error { return errHandler }})
	errs := make(chan error, 3)
	for i := 0; i < 3; i++ {
		go func() { errs <- w.Wait() }()
	}
	for i := 0; i < 3; i++ {
		select {
		case err := <-errs:
			if !errors.Is(err, errHandler) {
				t.Errorf("Wait = %v, want the handler's error", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Wait did not return")
		}
	}
	select {
	case <-w.Done():
	default:
		t.Fatal("Wait returned before Done closed")
	}
	if err := w.Wait(); err != w.Err() {
		t.Errorf("Wait after Done = %v, Err %v; want the same", err, w.Err())
	}
	noWatcherLeft(t)
}

// waitBounded is w.Wait, or a test failure if it does not return.
func waitBounded(t *testing.T, w *Watcher) error {
	t.Helper()
	errs := make(chan error, 1)
	go func() { errs <- w.Wait() }()
	select {
	case err := <-errs:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("Wait did not return")
		return nil
	}
}

// TestWatchAsyncHandlerPanic: a handler's panic ends the watch with a
// *WatchPanicError holding the value and the stack, instead of crashing
// the process; Done closes and no goroutine is left. A panic with an
// error is seen through by errors.Is.
func TestWatchAsyncHandlerPanic(t *testing.T) {
	for name, v := range map[string]any{"a string": "boom", "an error": errHandler} {
		t.Run(name, func(t *testing.T) {
			s := &watchServer{events: []string{heartbeat(t, 1)}}
			w := s.client(t).WatchAsync(boundedCtx(t), testProject, testConv, Handlers{Heartbeat: func(Heartbeat) error { panic(v) }})
			err := waitBounded(t, w)
			var pe *WatchPanicError
			if !errors.As(err, &pe) || pe.Value != v {
				t.Fatalf("Wait = %T %v, want a *WatchPanicError of %v", err, err, v)
			}
			if want := fmt.Sprint(v); !bytes.Contains([]byte(pe.Error()), []byte(want)) {
				t.Errorf("Error() = %q, want the value %q in it", pe.Error(), want)
			}
			if !bytes.Contains(pe.Stack, []byte("TestWatchAsyncHandlerPanic")) {
				t.Errorf("Stack does not reach the panicking handler:\n%s", pe.Stack)
			}
			if errors.Is(err, errHandler) != (v == errHandler) {
				t.Errorf("errors.Is(err, errHandler) = %v for a panic of %v", errors.Is(err, errHandler), v)
			}
			noWatcherLeft(t)
		})
	}
}

// TestWatchAsyncNilClient: WatchAsync on a nil *Client panics inside the
// watch, as Watch does on the caller's goroutine; the Watcher reports it
// as a *WatchPanicError over the runtime error rather than crashing.
func TestWatchAsyncNilClient(t *testing.T) {
	var c *Client
	err := waitBounded(t, c.WatchAsync(boundedCtx(t), testProject, testConv, Handlers{}))
	var pe *WatchPanicError
	var re runtime.Error
	if !errors.As(err, &pe) || !errors.As(err, &re) {
		t.Fatalf("Wait = %T %v, want a *WatchPanicError over a runtime.Error", err, err)
	}
	noWatcherLeft(t)
}

// TestZeroWatcher: the zero Watcher has already ended with a nil Err:
// Done is closed, Stop does nothing, and Wait returns at once.
func TestZeroWatcher(t *testing.T) {
	var w Watcher
	select {
	case <-w.Done():
	default:
		t.Fatal("the zero Watcher's Done is not closed")
	}
	w.Stop()
	w.Stop()
	if err := waitBounded(t, &w); err != nil || w.Err() != nil {
		t.Errorf("Wait = %v, Err %v; want nil", err, w.Err())
	}
}
