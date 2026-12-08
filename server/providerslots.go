package server

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// Provider slots (IMM-2017) enforce a provider's concurrency limit
// (providers.concurrency_limit, IMM-2006) on turns: a turn holds one of its
// provider's slots from its prompt being sent to the harness until the turn
// completes (or its session ends), and a provider with a
// limit of n runs at most n turns at once across every session
// on this server. One providerSlots is shared by the provider, planner and
// session APIs (ProviderAPI owns it). Waiters are granted in the order
// they asked, so callers take turns on a busy provider.
//
// The slots are per API process. The API runs as one replica
// (charts/huddle/templates/api.yaml), so that is per provider; during a rollout an old
// and a new API may briefly each run turns.

// providerSlots is every provider's line of turns, keyed by provider id.
type providerSlots struct {
	// limitOf reads a provider's current concurrency limit (nil: none). nil
	// (as in tests), or a failed read, falls back to the caller's limit.
	limitOf func(ctx context.Context, provider pgtype.UUID) (*int32, error)

	// limitTTL is how long a limit read through limitOf is kept (zero: not
	// kept, every ask reads), so thousands of waiting sessions do not each
	// read the database on every attempt (IMM-2438). setLimit refreshes it
	// at once when the provider is edited.
	limitTTL time.Duration

	mu     sync.Mutex
	lines  map[string]*slotLine
	limits map[string]cachedLimit
}

// cachedLimit is a limit read at at, nil for none.
type cachedLimit struct {
	limit *int32
	at    time.Time
}

// slotLine is one provider's turns: how many hold a slot, and who waits.
type slotLine struct {
	// limit is the provider's limit as last read; 0 means unlimited.
	limit   int
	running int
	waiting []*providerSlot
	// skips counts the grants to waiters that were not tickets while a ticket
	// waited; at ticketEvery the next grant goes to the oldest ticket.
	skips int
}

// ticketEvery bounds how long the tickets wait behind waiters that hold a
// pod (IMM-2438): after this many grants to such waiters while a ticket
// waits, the next grant goes to the oldest ticket. A steady stream of
// follow-up turns, which are all served first, can therefore delay the
// launch line by at most this many turns per launch, never starve it. A
// count rather than a clock, so it is the same under any load and a test can
// state it.
const ticketEvery = 4

// providerSlot is one turn's claim on a slot. ready closes once it is
// granted; release gives it back, or leaves the line if it was never
// granted.
type providerSlot struct {
	s        *providerSlots
	key      string
	ready    chan struct{}
	granted  bool
	released bool
	// launchAt, when not zero, makes this a launch ticket (IMM-2438): a
	// session that has no harness pod yet and asks for its first turn's
	// slot before it launches one. Tickets are served by launchAt (when the
	// session's first waiting message was accepted), after every waiter
	// that already holds a pod; see join.
	launchAt time.Time
}

func newProviderSlots() *providerSlots { return &providerSlots{lines: map[string]*slotLine{}} }

// acquire joins provider's line for one turn. It reads the provider's
// current limit, so an edit applies from the next turn asked for; when the
// read is not possible it uses fallback (the limit the caller started
// with), but only for a line nobody else is on, so one caller's stale
// limit never overrides a fresher one. The slot's ready channel closes once
// it is granted: at once when the provider has room and nobody is ahead.
func (s *providerSlots) acquire(ctx context.Context, provider pgtype.UUID, fallback *int32) *providerSlot {
	limit, fresh := s.readLimit(ctx, provider, fallback)
	return s.join(slotKey(provider), limit, fresh, time.Time{})
}

// readLimit is provider's current limit as a count and whether it was read
// (as opposed to the caller's fallback), from the cache when it holds a fresh
// one.
func (s *providerSlots) readLimit(ctx context.Context, provider pgtype.UUID, fallback *int32) (int, bool) {
	if s.limitOf == nil || !provider.Valid {
		return limitValue(fallback), false
	}
	key := slotKey(provider)
	if s.limitTTL > 0 {
		s.mu.Lock()
		c, ok := s.limits[key]
		s.mu.Unlock()
		if ok && time.Since(c.at) < s.limitTTL {
			return limitValue(c.limit), true
		}
	}
	cur, err := s.limitOf(ctx, provider)
	if err != nil {
		return limitValue(fallback), false
	}
	if s.limitTTL > 0 {
		s.mu.Lock()
		if s.limits == nil {
			s.limits = map[string]cachedLimit{}
		}
		s.limits[key] = cachedLimit{limit: cur, at: time.Now()}
		s.mu.Unlock()
	}
	return limitValue(cur), true
}

// acquireLaunch is acquire for a launch ticket (IMM-2438): a session
// with no harness pod yet takes its place in the provider's line before the
// pod is launched, so a pod exists only for a turn that is about to run.
// at is when the session's oldest message still waiting was accepted:
// tickets are granted in that order, also when they join late, as the runs
// rebuilt after a restart do. A ticket is behind every waiter that already
// holds a pod (a parent taking its slot back, a follow-up turn), which a
// slot unblocks at once and which would otherwise hold its pod for as long
// as the backlog; and it is ahead of nothing but later tickets. A zero at
// makes it a waiter like any other turn, which is what a dispatched child
// is: its parent holds a pod and waits on it.
func (s *providerSlots) acquireLaunch(ctx context.Context, provider pgtype.UUID, fallback *int32, at time.Time) *providerSlot {
	limit, fresh := s.readLimit(ctx, provider, fallback)
	return s.join(slotKey(provider), limit, fresh, at)
}

// slotKey names a provider in providerSlots.
func slotKey(provider pgtype.UUID) string {
	if !provider.Valid {
		return ""
	}
	return uuidString(provider)
}

// limitValue is a stored limit as a count, 0 for none.
func limitValue(l *int32) int {
	if l == nil || *l < 0 {
		return 0
	}
	return int(*l)
}

// join adds a waiter to key's line under limit (0: unlimited). An
// authoritative limit (one just read) replaces the line's; another only
// sets a new line's.
func (s *providerSlots) join(key string, limit int, authoritative bool, launchAt time.Time) *providerSlot {
	p := &providerSlot{s: s, key: key, ready: make(chan struct{}), launchAt: launchAt}
	s.mu.Lock()
	defer s.mu.Unlock()
	line := s.lines[key]
	if line == nil {
		line = &slotLine{limit: limit}
		s.lines[key] = line
	} else if authoritative {
		line.limit = limit
	}
	line.insertLocked(p)
	line.grantLocked()
	return p
}

// insertLocked puts p in the line: after every waiter that is not a launch
// ticket (first come first served among those), and among the tickets in
// the order of their launchAt, a tie going behind the one already there. A
// waiter with no ticket goes to the back of its tier, which for a line
// without tickets is the back. s.mu must be held.
func (l *slotLine) insertLocked(p *providerSlot) {
	i := len(l.waiting)
	for i > 0 {
		w := l.waiting[i-1]
		// w is behind p when it is a ticket and p is not, or both are
		// tickets and w's turn is later.
		if w.launchAt.IsZero() || (!p.launchAt.IsZero() && !w.launchAt.After(p.launchAt)) {
			break
		}
		i--
	}
	l.waiting = append(l.waiting, nil)
	copy(l.waiting[i+1:], l.waiting[i:])
	l.waiting[i] = p
}

// setLimit applies an edited limit to provider's line at once (the
// provider API calls it), so raising it grants waiters without waiting for
// the next acquire.
func (s *providerSlots) setLimit(provider pgtype.UUID, limit *int32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limitTTL > 0 {
		if s.limits == nil {
			s.limits = map[string]cachedLimit{}
		}
		s.limits[slotKey(provider)] = cachedLimit{limit: limit, at: time.Now()}
	}
	if line := s.lines[slotKey(provider)]; line != nil {
		line.limit = limitValue(limit)
		line.grantLocked()
	}
}

// grantLocked grants waiters, first come first served, while the provider
// has room, except that after ticketEvery grants to waiters that are not
// tickets while a ticket waits, the oldest ticket goes next. s.mu must be
// held.
func (l *slotLine) grantLocked() {
	for len(l.waiting) > 0 && (l.limit == 0 || l.running < l.limit) {
		i := 0
		if l.skips >= ticketEvery {
			if t := l.firstTicketLocked(); t >= 0 {
				i = t
			}
		}
		p := l.waiting[i]
		if i == 0 {
			l.waiting = l.waiting[1:]
		} else {
			l.waiting = append(l.waiting[:i], l.waiting[i+1:]...)
		}
		switch {
		case !p.launchAt.IsZero():
			l.skips = 0
		case l.firstTicketLocked() >= 0:
			l.skips++
		}
		p.granted = true
		l.running++
		close(p.ready)
	}
}

// firstTicketLocked is the index of the oldest ticket waiting, or -1. The
// waiters that are not tickets come first, so the scan is as long as they
// are.
func (l *slotLine) firstTicketLocked() int {
	for i, w := range l.waiting {
		if !w.launchAt.IsZero() {
			return i
		}
	}
	return -1
}

// positions is every waiting slot's index in its provider's line, for a
// reader that needs many (the activity panel's requests read) and would otherwise scan a line of
// thousands once per message.
func (s *providerSlots) positions() map[*providerSlot]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[*providerSlot]int{}
	for _, l := range s.lines {
		for i, w := range l.waiting {
			out[w] = i
		}
	}
	return out
}

// release gives the slot back, or leaves the line if it was not granted
// yet, and grants the next waiter. It may be called more than once.
func (p *providerSlot) release() {
	if p == nil {
		return
	}
	s := p.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.released {
		return
	}
	p.released = true
	line := s.lines[p.key]
	if line == nil {
		return
	}
	if p.granted {
		line.running--
	} else {
		for i, w := range line.waiting {
			if w == p {
				line.waiting = append(line.waiting[:i], line.waiting[i+1:]...)
				break
			}
		}
	}
	line.grantLocked()
	if line.running == 0 && len(line.waiting) == 0 {
		delete(s.lines, p.key)
	}
}

// promote moves a slot that is still waiting to the front of its
// provider's line, so it is the next one granted (IMM-2025, "process
// next"). It reports whether the slot is waiting now: false for one already
// granted or given back, which is in no line. Moving the slot that is
// already first is not a change.
func (p *providerSlot) promote() bool {
	if p == nil {
		return false
	}
	s := p.s
	s.mu.Lock()
	defer s.mu.Unlock()
	line := s.lines[p.key]
	if line == nil {
		return false
	}
	for i, w := range line.waiting {
		if w == p {
			copy(line.waiting[1:i+1], line.waiting[:i])
			line.waiting[0] = p
			// Promoted, it is a waiter like any other from now on, so the
			// tickets behind it stay behind the waiters that join later.
			p.launchAt = time.Time{}
			return true
		}
	}
	return false
}

// counts is key's turns holding a slot and waiting for one.
func (s *providerSlots) counts(key string) (running, waiting int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if line := s.lines[key]; line != nil {
		return line.running, len(line.waiting)
	}
	return 0, 0
}

// lineIndex is the slot's place in its provider's line of waiters (0: the
// next one granted), or -1 when it is not waiting (granted, given back, or
// nil).
func (p *providerSlot) lineIndex() int {
	if p == nil {
		return -1
	}
	s := p.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if line := s.lines[p.key]; line != nil {
		for i, w := range line.waiting {
			if w == p {
				return i
			}
		}
	}
	return -1
}

// isGranted reports whether the slot is granted and not given back yet.
func (p *providerSlot) isGranted() bool {
	if p == nil {
		return false
	}
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	return p.granted && !p.released
}

// A parent yields its slot while a dispatch waits on a child (IMM-2654). The
// run goroutine owns the run's slot, so the yield and the re-acquire are
// requests to it (the slotOps case of the run loop, in sessionrun.go).

// slotOp is a dispatch asking the run goroutine to give its turn's provider
// slot back (reacquire false) or to take one again (reacquire true). reply
// is buffered, so the loop never blocks on a caller that has gone.
type slotOp struct {
	reacquire bool
	reply     chan slotOpResult
}

// slotOpResult answers a slotOp.
type slotOpResult struct {
	err error
}

var (
	// errSlotNotYielded: reacquireSlot with no yieldSlot before it.
	errSlotNotYielded = errors.New("the run's slot was not yielded")
	// errSlotTurnOver: the turn ended (a cancel, a completion) while its
	// slot was yielded, so there is no slot to take back.
	errSlotTurnOver = errors.New("the turn ended while its provider slot was yielded")
)

// slotOp sends op to the run goroutine and returns its reply channel. It
// does not honour the caller's context while sending, so an op is either
// applied and answered or never applied: the yield count cannot go out of
// step with the caller's view. It fails only when the run has finished.
func (r *sessionRun) slotOp(reacquire bool) (chan slotOpResult, error) {
	op := slotOp{reacquire: reacquire, reply: make(chan slotOpResult, 1)}
	select {
	case r.slotOps <- op:
		return op.reply, nil
	case <-r.finished:
		return nil, errLabRunEnded
	}
}

// yieldSlot gives the run's provider slot back while a dispatch waits on a
// child (IMM-2654): the parent's turn stays open but holds no slot, so a
// child (or anyone else) can take it, which with concurrency_limit 1 is
// the only way the child can run. Every yieldSlot is paired with one
// reacquireSlot, also when the dispatch fails. Dispatches that overlap
// share the yield: the slot goes back at the first and is taken again after
// the last. It returns an error only when the run has ended, in which case
// there is nothing to take back. ctx is not consulted: the yield is a
// request the run answers at once, and it either happened or did not.
func (r *sessionRun) yieldSlot(context.Context) error {
	reply, err := r.slotOp(false)
	if err != nil {
		return err
	}
	select {
	case res := <-reply:
		return res.err
	case <-r.finished:
		return errLabRunEnded
	}
}

// reacquireSlot ends a yieldSlot and blocks until the run holds a provider
// slot again. It joins the back of the provider's line, so it never jumps a
// waiter already queued. With overlapping dispatches every reacquireSlot
// waits for the one shared grant, taken after the last of them, so a
// caller may send its tool result when its own call returns nil. It
// returns errLabRunEnded if the run ends first, errSlotTurnOver if the turn
// ended meanwhile, errSlotNotYielded for an unpaired call, and ctx's error
// if ctx is done first; the yield is balanced in every case, and a slot
// queued for the abandoned wait is the turn's own, given back when the turn
// ends.
func (r *sessionRun) reacquireSlot(ctx context.Context) error {
	reply, err := r.slotOp(true)
	if err != nil {
		return err
	}
	select {
	case res := <-reply:
		return res.err
	case <-r.finished:
		return errLabRunEnded
	case <-ctx.Done():
		return ctx.Err()
	}
}
