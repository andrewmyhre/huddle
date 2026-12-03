package client

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
)

// ErrWatchStopped is a Watcher's Err after Stop ended it (IMM-2214). It
// wraps context.Canceled, so errors.Is(err, context.Canceled) holds for it
// as for a cancelled ctx; errors.Is(err, ErrWatchStopped) holds only when
// Stop ended the watch, not when the caller's ctx did.
var ErrWatchStopped = fmt.Errorf("the watch was stopped: %w", context.Canceled)

// WatchPanicError is a Watcher's Err when its watch panicked: a handler
// (or reply) panicked, or the watch was started on a nil *Client. The
// Watcher recovers the panic on its own goroutine, where nobody else
// could, so one bad handler does not take the process down; Done is
// closed as for any other ending. Value is what was passed to panic and
// Stack the watcher goroutine's stack where it was recovered.
type WatchPanicError struct {
	Value any
	Stack []byte
}

func (e *WatchPanicError) Error() string { return fmt.Sprintf("the watch panicked: %v", e.Value) }

// Unwrap is Value when it is an error (a runtime error, say), so errors.Is
// and errors.As see through to it.
func (e *WatchPanicError) Unwrap() error {
	err, _ := e.Value.(error)
	return err
}

// Watcher is a watch running in its own goroutine, as WatchAsync,
// SendMessageResponse.WatchAsync and StructuredResponse.WatchReplyAsync
// start it (IMM-2214). It runs the blocking call it is named after, so it
// delivers, logs (WithLogger) and ends exactly as that call does, but for
// a panic, which it recovers; Err is what that call returned.
//
// Handlers run on the watcher's goroutine, one event at a time, never
// concurrently with each other. They must not block for long, since the
// watch reads nothing while one runs, and they must synchronise any state
// they share with the caller's goroutine.
//
// A Watcher that is not stopped watches until the blocking call ends:
// Client.WatchAsync on an idle session polls until its ctx ends or Stop
// is called, as Client.Watch does, since an idle session's next message
// continues it.
//
// A panic in a handler (or reply) ends the watch with a *WatchPanicError
// rather than crashing the process; see WatchPanicError.
//
// Every method is safe to call from any goroutine, a handler included,
// except Wait. Start a Watcher with one of the WatchAsync functions; the
// zero Watcher is one that has already ended with a nil Err: Done is
// closed, Stop does nothing and Wait returns nil at once.
type Watcher struct {
	done   chan struct{}
	cancel context.CancelCauseFunc
	// err is set before done closes, and read only after.
	err error
}

// Done is closed once the watch has ended, for whatever reason: on its
// own (as the blocking call returns), through the caller's ctx, or through
// Stop. It is closed exactly once, and Err is final from then on.
func (w *Watcher) Done() <-chan struct{} {
	if w.done == nil {
		return closedDone
	}
	return w.done
}

// closedDone is the zero Watcher's Done.
var closedDone = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

// Err is what the blocking call returned, once Done is closed: nil for a
// watch that ended cleanly or through a handler's StopWatch, the ctx's
// error when the caller's ctx ended it, ErrWatchStopped when Stop did, and
// otherwise the call's own error (a handler's, an API error, a
// *TurnFailedError and so on). Before Done is closed it is nil.
func (w *Watcher) Err() error {
	select {
	case <-w.Done():
		return w.err
	default:
		return nil
	}
}

// Stop asks the watch to end and returns at once, without waiting, so it
// is safe to call from anywhere, one of the watch's own handlers included.
// No event is delivered after the watch sees the Stop, but a handler
// already running may still be finishing until Done is closed: call Wait
// to wait for that. Err is then ErrWatchStopped, unless the watch had
// already ended some other way first, in which case Stop changes nothing.
// It is safe to call more than once, and after the watch has ended.
//
// To end the watch from a handler, return StopWatch rather than calling
// Stop: Err is then nil. A handler that calls Stop and returns nil ends
// it with ErrWatchStopped, and one that returns an error ends it with that
// error, except that an error wrapping context.Canceled (what a call the
// Stop cut short returns) reads as ErrWatchStopped.
func (w *Watcher) Stop() {
	if w.cancel != nil {
		w.cancel(ErrWatchStopped)
	}
}

// Wait blocks until Done is closed and returns Err. After Wait returns, no
// handler is running or will run. So w.Stop(); err := w.Wait() ends the
// watch and waits for it.
//
// NEVER call Wait from one of the watch's own handlers (or reply). The
// watch waits for the handler to return and the handler waits for the
// watch to end, so it deadlocks for good: neither Stop nor the ctx ending
// can recover it, and the watcher goroutine leaks. To end the watch from a
// handler, return StopWatch.
func (w *Watcher) Wait() error {
	<-w.Done()
	return w.err
}

// startWatcher runs watch in a goroutine with a ctx derived from ctx, and
// returns its Watcher at once.
func startWatcher(ctx context.Context, watch func(context.Context) error) *Watcher {
	ctx, cancel := context.WithCancelCause(ctx)
	w := &Watcher{done: make(chan struct{}), cancel: cancel}
	go func() {
		var err error
		defer func() {
			// A panic here would crash the process, since no caller is on
			// this goroutine to recover it: it ends the watch instead.
			if v := recover(); v != nil {
				err = &WatchPanicError{Value: v, Stack: debug.Stack()}
			}
			w.err = err
			cancel(nil)
			close(w.done)
		}()
		err = watch(ctx)
		// Stop's cause wins only over an error the cancellation caused. A
		// watch that ended on its own keeps its own result, and one the
		// caller's ctx ended first keeps that ctx's error, since the first
		// cause is the one context.Cause reports.
		if err != nil && errors.Is(err, context.Canceled) && errors.Is(context.Cause(ctx), ErrWatchStopped) {
			err = ErrWatchStopped
		}
	}()
	return w
}

// WatchAsync is Watch in its own goroutine: it returns a *Watcher at
// once, whose Err, after Done, is what Watch would have returned. See
// Watcher for how handlers run and how Stop and ctx end it.
func (c *Client) WatchAsync(ctx context.Context, projectID, sessionID string, h Handlers, opts ...WatchOption) *Watcher {
	return startWatcher(ctx, func(ctx context.Context) error {
		return c.Watch(ctx, projectID, sessionID, h, opts...)
	})
}

// WatchAsync is SendMessageResponse.Watch in its own goroutine: it
// returns a *Watcher at once, whose Err, after Done, is what Watch would
// have returned (ErrNoClient and ErrNoPromptID included). See Watcher.
func (r *SendMessageResponse) WatchAsync(ctx context.Context, h Handlers) *Watcher {
	return startWatcher(ctx, func(ctx context.Context) error { return r.Watch(ctx, h) })
}

// WatchReplyAsync is WatchReply in its own goroutine: it returns a
// *Watcher at once, whose Err, after Done, is what WatchReply would have
// returned. reply runs on the watcher's goroutine, as the handlers do. See
// Watcher.
func (r *StructuredResponse[T]) WatchReplyAsync(ctx context.Context, h Handlers, reply func(T, TurnCompleted) error) *Watcher {
	return startWatcher(ctx, func(ctx context.Context) error { return r.WatchReply(ctx, h, reply) })
}
