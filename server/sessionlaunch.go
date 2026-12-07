package server

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/harness/runtime"
)

// The launch line (IMM-2438). A session's harness pod is launched only
// once its first turn has its provider's slot, so a session waiting for
// the provider holds no pod: thousands can be accepted at once and be worked
// through at a concurrency_limit of 1, a few pods at a time. The wait is the
// provider's own line (providerslots.go) as a launch ticket, ordered by when
// the session's oldest waiting message was accepted. It has no timer: a
// turn may wait hours behind a backlog. The session reads queued while
// it waits and the activity panel numbers it like any waiting turn.
//
// The slot is held through the launch, so the first turn is the one that
// launched it. A launch the cluster's quota refuses (every pod of the
// namespace's quota in use) is a wait too, not a failure: the run gives the
// slot back, waits a doubling backoff, and joins the line again in the same
// place, so it never holds a slot while it waits for a pod to end.

// The retry bounds of a launch the quota refused (IMM-2438).
const (
	defaultQuotaBackoff    = time.Second
	defaultQuotaBackoffMax = 30 * time.Second
	// defaultQuotaNoticeEvery is how often a run that keeps waiting for quota
	// says why again, so the reason is on screen however long the wait.
	defaultQuotaNoticeEvery = 10 * time.Minute
	// defaultLaunchBound bounds one call to the launcher: a hung call to the
	// cluster holds the provider's slot.
	defaultLaunchBound = 5 * time.Minute
	// defaultChildQuotaWait is how long a dispatched child's launch waits for
	// quota before it fails (IMM-2657): its parent is blocked on the result and
	// holds a pod, so unlike a session, whose client only tracks it, the wait
	// has to end, with an error result the parent can carry on from.
	defaultChildQuotaWait = 5 * time.Minute
)

// NoticeLaunchWaiting is the notice, stored once, of a launch the cluster's
// quota refused: the agent starts when a pod of the namespace ends.
const NoticeLaunchWaiting = "launch_waiting"

// errLaunchAborted: the run ended while it waited to launch (a stop, the
// server stopping, a newer launch taking over); launchEnd says how.
var errLaunchAborted = errors.New("the conversation ended before its harness was launched")

// launchKey is where the run stands in its provider's line: when its oldest
// message that is still unsent was accepted, so a run rebuilt after a
// restart takes the place it had. A dispatched child has none (zero): its
// parent holds a pod and waits on it, so it is served ahead of the tickets.
// Only while it is still single-reply: a resumed child (IMM-3101) queues like
// any session.
func (r *sessionRun) launchKey() time.Time {
	if r.parentID != "" && r.singleReply {
		return time.Time{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var at time.Time
	for i := range r.prompts {
		if r.prompts[i].sent || r.prompts[i].done {
			continue
		}
		if at.IsZero() || r.prompts[i].sentAt.Before(at) {
			at = r.prompts[i].sentAt
		}
	}
	if at.IsZero() {
		at = r.c.now()
	}
	return at
}

// quotaGate is the namespace's "no room for a pod" state, shared by every
// run of the runner (IMM-2438): the first launch the quota refuses closes it,
// every other launch waits at it instead of asking the cluster too, and it
// opens when a pod of this server ends or, as a backstop for pods that end
// elsewhere, after a doubling backoff. Opening wakes the waiting runs one at
// a time, oldest first, each joining its provider's line before the next is
// woken, so the oldest ticket is the one granted the room that freed.
type quotaGate struct {
	mu      sync.Mutex
	blocked bool
	waiters []*gateWaiter
	timer   *time.Timer
	next    time.Duration
	// err is the refusal that closed it, for the notice of runs that were
	// not the one refused.
	err error
}

// gateWaiter is one run waiting at the gate: at is its line key (zero for a
// run that holds a pod or whose parent does, which go first), wake closes
// when it may join the line again and joined when it has.
type gateWaiter struct {
	at     time.Time
	wake   chan struct{}
	joined chan struct{}
	once   sync.Once
}

// done says the waiter is in its line (or gone), letting the gate wake the
// next one.
func (w *gateWaiter) done() { w.once.Do(func() { close(w.joined) }) }

// isClosed reports whether the gate is closed now.
func (g *quotaGate) isClosed() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.blocked
}

// wait registers a waiter at the gate in its place (by at), or returns nil
// when the gate is open.
func (g *quotaGate) wait(at time.Time) *gateWaiter {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.blocked {
		return nil
	}
	w := &gateWaiter{at: at, wake: make(chan struct{}), joined: make(chan struct{})}
	i := len(g.waiters)
	for i > 0 {
		prev := g.waiters[i-1]
		if prev.at.IsZero() || (!at.IsZero() && !prev.at.After(at)) {
			break
		}
		i--
	}
	g.waiters = append(g.waiters, nil)
	copy(g.waiters[i+1:], g.waiters[i:])
	g.waiters[i] = w
	return w
}

// leave takes w off the gate, a run that ended while it waited.
func (g *quotaGate) leave(w *gateWaiter) {
	g.mu.Lock()
	for i, x := range g.waiters {
		if x == w {
			g.waiters = append(g.waiters[:i], g.waiters[i+1:]...)
			break
		}
	}
	g.mu.Unlock()
	w.done()
}

// refuse closes the gate for the current backoff and doubles the next one,
// up to max. A gate already closed stays as it is, so launches that were
// already asking when it closed do not double it again.
func (g *quotaGate) refuse(base, max time.Duration, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.blocked {
		return
	}
	d := g.next
	if d <= 0 {
		d = base
	}
	g.next = min(d*2, max)
	g.blocked, g.err = true, err
	g.timer = time.AfterFunc(d, g.open)
}

// reason is the refusal that closed the gate.
func (g *quotaGate) reason() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.err
}

// open lets the waiting launches go on, oldest first, each in its line
// before the next is woken (a second at most for one that is slow to). A
// no-op when the gate is open.
func (g *quotaGate) open() {
	g.mu.Lock()
	if !g.blocked {
		g.mu.Unlock()
		return
	}
	g.blocked = false
	ws := g.waiters
	g.waiters = nil
	if g.timer != nil {
		g.timer.Stop()
	}
	g.mu.Unlock()
	for _, w := range ws {
		close(w.wake)
		select {
		case <-w.joined:
		case <-time.After(time.Second):
		}
	}
}

// succeeded ends the backoff: the next refusal starts from the base again.
func (g *quotaGate) succeeded() {
	g.mu.Lock()
	g.next = 0
	g.mu.Unlock()
}

// launchInLine launches the run's harness, once the provider's slot is
// granted, and returns the session with the slot, which the run goes on to
// hold for its first turn. A refusal for quota is waited out at the quota
// gate and retried without end (a session) or for childQuotaWait (a
// dispatched child); one that can never be met fails at once. Any other
// error is the launch's; errLaunchAborted means the run ended first. The
// slot is given back on every error, and a run that waits for quota holds
// none.
//
// The status is stored once: queued when the run first has to wait (for the
// slot or for quota), running when the launch has succeeded. A refusal and
// the retry after it write nothing more.
func (r *sessionRun) launchInLine(base context.Context, launcher LabLauncher) (LabSession, *providerSlot, error) {
	at := r.launchKey()
	gate := &r.c.quota
	var (
		quotaSince, noticedAt time.Time
		lastRefusal           error
	)
	defer r.setLaunchWaiting(false)
	var woken *gateWaiter
	for {
		r.setLaunchWaiting(true)
		if w := gate.wait(at); w != nil {
			// No room for a pod in the namespace: wait for it, holding no
			// slot and asking nothing, and say why once.
			if lastRefusal == nil {
				lastRefusal = gate.reason()
			}
			if quotaSince.IsZero() {
				quotaSince = time.Now()
			}
			if noticedAt.IsZero() && lastRefusal != nil {
				noticedAt = time.Now()
				r.quotaNotice(lastRefusal)
			}
			if !r.waitAtQuotaGate(w, lastRefusal, quotaSince, &noticedAt) {
				if lastRefusal != nil && r.childQuotaExpired(quotaSince) && !r.launchStopped(base) {
					return nil, nil, lastRefusal
				}
				return nil, nil, errLaunchAborted
			}
			woken = w
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), labWriteTimeout)
		slot := r.c.slots.acquireLaunch(ctx, r.provider, r.launchLimit, at)
		cancel()
		if woken != nil {
			// In line: the gate may wake the next run.
			woken.done()
			woken = nil
		}
		r.slotWait.Store(slot)
		if !r.awaitLaunchSlot(slot) {
			slot.release()
			r.slotWait.Store(nil)
			return nil, nil, errLaunchAborted
		}
		if gate.isClosed() {
			// The quota refused another launch while this one waited for its
			// turn: go and wait at the gate, which gives the slot on.
			slot.release()
			r.slotWait.Store(nil)
			continue
		}
		if r.c.projectDeleting(r.projectID) {
			// The project is being deleted (IMM-2446): its storage is going,
			// so the pod is not launched. The slot goes to the next in line.
			slot.release()
			r.slotWait.Store(nil)
			return nil, nil, errLaunchAborted
		}
		// The pod is being created: no longer a wait a redirect may move.
		r.setLaunchWaiting(false)
		sess, err := r.launchBounded(launcher)
		if err == nil {
			gate.succeeded()
			r.slotGranted()
			return sess, slot, nil
		}
		slot.release()
		r.slotWait.Store(nil)
		if r.launchStopped(base) {
			return nil, nil, errLaunchAborted
		}
		if !runtime.IsQuotaRefused(err) {
			return nil, nil, err
		}
		if why, never := runtime.QuotaUnsatisfiable(err); never {
			return nil, nil, fmt.Errorf("%s, so waiting cannot help and the launch is not retried: %w", why, err)
		}
		lastRefusal = err
		now := time.Now()
		if quotaSince.IsZero() {
			quotaSince = now
		}
		if r.childQuotaExpired(quotaSince) {
			return nil, nil, err
		}
		if noticedAt.IsZero() {
			noticedAt = now
			r.quotaNotice(err)
			r.log.Info("session: launch refused by the quota; waiting for room", zap.Error(err))
		}
		r.slotWaiting()
		gate.refuse(r.c.quotaBackoff, r.c.quotaBackoffMax, err)
	}
}

// launchStopped reports whether the run ended while its launch was under
// way, by a stop or by its own context being cancelled with the server still
// up (a delete, a parent stopping its child): the launch's error is then the
// cancellation, and the end is the stop's. The server stopping is not one:
// that launch fails as it always did.
func (r *sessionRun) launchStopped(base context.Context) bool {
	select {
	case <-r.stopReq:
		return true
	default:
	}
	return r.ctx.Err() != nil && base.Err() == nil
}

// childQuotaExpired reports whether a dispatched child has waited for quota
// since since for longer than childQuotaWait (a session never expires).
func (r *sessionRun) childQuotaExpired(since time.Time) bool {
	return r.parentID != "" && r.c.childQuotaWait > 0 && !since.IsZero() && time.Since(since) >= r.c.childQuotaWait
}

// quotaNotice stores the notice of a launch the quota refused.
func (r *sessionRun) quotaNotice(err error) {
	r.notice(SessionNotice{Code: NoticeLaunchWaiting, Text: r.scrub.text("The agent is waiting for room in the cluster: " + err.Error() + ". It starts when a pod ends.")})
}

// waitAtQuotaGate waits for the gate ch to open and reports true when it
// did, false when the run ended (or, for a child, its quota wait ran out).
// While it waits it says why again every quotaNoticeEvery, so a session that
// has been waiting for hours still shows the reason.
func (r *sessionRun) waitAtQuotaGate(w *gateWaiter, refusal error, since time.Time, noticedAt *time.Time) bool {
	r.slotWaiting()
	r.lineOnce.Do(func() { close(r.lineC) })
	for {
		wake := r.c.quotaNoticeEvery
		if wake <= 0 {
			wake = 24 * time.Hour
		}
		if r.parentID != "" && r.c.childQuotaWait > 0 && !since.IsZero() {
			wake = min(wake, max(time.Until(since.Add(r.c.childQuotaWait)), time.Millisecond))
		}
		t := time.NewTimer(wake)
		got := r.launchWait(w.wake, t.C)
		t.Stop()
		if !got {
			r.c.quota.leave(w)
			return false
		}
		select {
		case <-w.wake:
			return true
		default:
		}
		if r.childQuotaExpired(since) {
			// Off the gate, or the next opening waits a second for it.
			r.c.quota.leave(w)
			return false
		}
		if refusal != nil && !noticedAt.IsZero() && time.Since(*noticedAt) >= r.c.quotaNoticeEvery {
			*noticedAt = time.Now()
			r.quotaNotice(refusal)
		}
	}
}

// launchBounded is launcher.Launch with a bound (launchBound), since a hung
// call to the cluster would hold the provider's slot for good, and with a
// stop that ends it: a person's stop while the pod is being created cancels
// the call. Launch's context also runs the harness (cancelling it stops the
// pod), so the call gets a context of its own that lives as long as the run
// and is cancelled only by the bound or the stop while the call is going.
func (r *sessionRun) launchBounded(launcher LabLauncher) (LabSession, error) {
	ctx, cancel := context.WithCancel(r.ctx)
	var timer *time.Timer
	if bound := r.c.launchBound; bound > 0 {
		timer = time.AfterFunc(bound, cancel)
	}
	over := make(chan struct{})
	go func() {
		select {
		case <-r.stopReq:
			cancel()
		case <-over:
		}
	}()
	sess, err := launcher.Launch(ctx, r.spec)
	close(over)
	if timer != nil && !timer.Stop() && r.ctx.Err() == nil {
		// The bound passed first: the context is cancelled, so a session the
		// call returned is already being stopped.
		select {
		case <-r.stopReq:
		default:
			return nil, fmt.Errorf("the launch did not finish within %s", r.c.launchBound)
		}
	}
	if err != nil {
		cancel()
	}
	return sess, err
}

func (r *sessionRun) setLaunchWaiting(v bool) {
	r.mu.Lock()
	r.launchWaiting = v
	r.mu.Unlock()
}

// awaitLaunchSlot waits for slot, which is granted at once when the provider
// has room. It stores queued only when the wait is real, as a turn's wait
// does (IMM-2413), and says the run is in line (lineC). It reports false if
// the run ended first.
func (r *sessionRun) awaitLaunchSlot(slot *providerSlot) bool {
	select {
	case <-slot.ready:
		return true
	default:
	}
	r.slotWaiting()
	r.lineOnce.Do(func() { close(r.lineC) })
	return r.launchWait(slot.ready, nil)
}

// launchWait blocks until ready closes or timer fires (true), or the run
// ends (false): a stop, a redirect, the run's context (the server stopping,
// a parent stopping its child) or a newer launch taking the session.
// Meanwhile it takes the messages people send, as the run's loop does once
// there is a harness: a message to a session waiting in line is stored
// queued at once and goes with the first turn, never blocking its sender
// for the length of the wait.
func (r *sessionRun) launchWait(ready <-chan struct{}, timer <-chan time.Time) bool {
	for {
		select {
		case <-ready:
			return true
		case <-timer:
			return true
		case req := <-r.promptReq:
			r.acceptWhileWaiting(req)
		case <-r.stopReq:
			return false
		case <-r.redirectReq:
			return false
		case <-r.ctx.Done():
			return false
		case <-r.supersededC:
			return false
		}
	}
}

// acceptWhileWaiting is the run loop's answer to a message (drive), for a
// run with no harness yet: nothing is sent, so it is recorded and answered.
func (r *sessionRun) acceptWhileWaiting(req labPromptReq) {
	r.mu.Lock()
	closing := r.closing
	r.mu.Unlock()
	if closing {
		req.reply <- labPromptResult{err: errLabRunEnded}
		return
	}
	if req.keyed.key != "" {
		m, found, err := r.keyedMessage(req.keyed)
		if err != nil {
			req.reply <- labPromptResult{err: err}
			return
		}
		if found {
			req.reply <- labPromptResult{replay: &m}
			return
		}
	}
	p := r.accept(req.text, req.author, req.schema, req.temperature, req.fresh, req.keyed, req.attachments...)
	if h := r.c.acceptHook; h != nil {
		h()
	}
	req.reply <- labPromptResult{prompt: r.promptAPI(p.N)}
}

// launchEnd is the final status of a run that ended before its harness was
// launched, ok when err says it did. Nothing was sent to an agent, so what
// the run still holds queued is kept for the next launch unless a person
// stopped it: a stop is final (finish unqueues the messages), the server
// stopping leaves the session resumable and a restart relaunches it in
// its place in the line.
func (r *sessionRun) launchEnd(base context.Context, err error) (string, bool) {
	if !errors.Is(err, errLaunchAborted) {
		return "", false
	}
	r.mu.Lock()
	redirected := false
	select {
	case <-r.redirectReq:
		redirected = !r.userStopped
	default:
	}
	stopped := r.userStopped
	r.mu.Unlock()
	switch {
	case stopped:
		return SessionStopped, true
	case base.Err() != nil:
		r.mu.Lock()
		r.endedLocked(SessionEndRollout)
		r.mu.Unlock()
		return SessionInterrupted, true
	case redirected:
		if r.singleReply {
			return SessionInterrupted, true
		}
		return SessionIdle, true
	}
	select {
	case <-r.supersededC:
		return SessionInterrupted, true
	default:
	}
	// The run's own context ended: someone ended the session on
	// purpose (a parent stopping its child), so it ends stopped, as a
	// user's stop does.
	r.requestStop()
	return SessionStopped, true
}
