package db

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// Policy sync across API pods (IMM-2194).
//
// The policy is held in memory in every API pod and stored in casbin_rule.
// During a rollout two pods serve at once, and a binding written through one
// was missing from the other until it restarted. The table now announces
// every change itself, and each pod listens:
//
//   - A trigger on casbin_rule (migration 000030) sends NOTIFY on
//     PolicyChannel once per statement that inserts, updates, deletes or
//     truncates a rule, in the same transaction as the change. Postgres
//     delivers it only if the transaction commits. Because it sits on the
//     table, no write site can forget it: the casbin adapter, the
//     organization store's SQL and a hand edit all notify.
//   - WatchPolicy holds one connection that LISTENs and reloads the whole
//     policy from the table on each notification. The pod that made the
//     change hears itself too, and reloads what it already has.
//   - A burst of notifications is merged into one reload, and the policy is
//     reloaded every minute with none, so a LISTEN connection that went
//     silent without failing costs at most a minute of staleness.
//   - When the connection drops, WatchPolicy reconnects with a doubling
//     delay and reloads once LISTEN is in place again, because a
//     notification sent while it was away is lost for good. LISTEN comes
//     before the reload so nothing written between the two is missed.
//
// Revocation reaches another pod within a notification, normally a few
// milliseconds, and within the reconnect delay at worst. A pod that cannot
// reach the database at all keeps the policy it last loaded.
//
// LISTEN needs a connection that stays on one backend: a direct one or a
// session-mode pooler. A transaction-mode pgbouncer would hand the
// notification to whichever client held the backend, or none.
//
// A reload reads the table off the enforcer's lock and bounds the read
// (Enforcer.LoadPolicy), so a slow or hung database never stalls Enforce.

// PolicyChannel is the Postgres channel the casbin_rule trigger notifies.
const PolicyChannel = "casbin_policy_changed"

// policyLockKey is the advisory lock key of compound binding changes
// (Enforcer.Atomically), arbitrary but fixed: "hudl" and "rbac" in ASCII.
const policyLockKey int64 = 0x6875646c_72626163

// bindingLockTimeout bounds waiting for the advisory lock. A holder runs a
// few queries, so a wait this long means the database is wedged.
const bindingLockTimeout = 30 * time.Second

// lockRetry is how long Atomically waits before trying the advisory lock
// again while another pod holds it.
const lockRetry = 15 * time.Millisecond

// Timings of WatchPolicy: the first reconnect delay and the cap it doubles
// to, how long a burst of notifications is given to finish before one reload
// serves all of it, and the interval of the safety net reload.
const (
	watchBackoffMin = 250 * time.Millisecond
	watchBackoffMax = 10 * time.Second
	watchCoalesce   = 50 * time.Millisecond
	watchResync     = 60 * time.Second
)

// ErrBindingLock is returned by Atomically when the database half of the
// binding lock cannot be taken, and also when it was lost while the change
// ran. In the second case fn has already RUN and its writes are committed,
// so the error means "not guaranteed to have been exclusive", not "nothing
// happened": a caller must not retry blindly. A fault, not a refusal.
var ErrBindingLock = errors.New("take the binding lock")

// policySync is the state of WatchPolicy, read by the tests.
type policySync struct {
	// listenerPID is the backend pid of the LISTEN connection while it is up
	// and loaded, and 0 while it is down.
	listenerPID atomic.Int64
	// reloads counts the reloads WatchPolicy made.
	reloads atomic.Int64
	// notified counts the notifications the listener received, before any
	// are merged into one reload.
	notified atomic.Int64
	// lastPayload is the payload of the latest notification received, and
	// reloadedPayload the latest one a finished reload covered. A test sends
	// a notification of its own with a payload of its choosing and waits for
	// it to be reloaded, which means every change committed before it was.
	lastPayload, reloadedPayload atomic.Value // string

	// The following override the defaults when set: the reconnect delays, the
	// wait that merges a burst of notifications into one reload, the safety
	// net reload interval, and the bound on a read of the policy.
	backoffMin, backoffMax time.Duration
	coalesce, resync       time.Duration
	loadTimeout            time.Duration
	// beforeSwap, when set, runs after a read of the policy and before its
	// swap, with the read's number. A test pauses a read there.
	beforeSwap func(seq uint64)
}

// WatchPolicy keeps the enforcer's policy equal to the stored one: see the
// comment above. It blocks until ctx is done and returns nil then; run it in
// its own goroutine. log, when not nil, is told of each connection that
// failed and is about to be retried. It refuses an enforcer with no pool.
func (e *Enforcer) WatchPolicy(ctx context.Context, log func(msg string, err error)) error {
	if e.pool == nil {
		return errors.New("watch policy: the enforcer has no database")
	}
	lo, hi := e.sync.backoffMin, e.sync.backoffMax
	if lo <= 0 {
		lo = watchBackoffMin
	}
	if hi <= 0 {
		hi = watchBackoffMax
	}
	delay := lo
	for ctx.Err() == nil {
		loaded, err := e.listenOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if log != nil {
			log("policy listener lost, reconnecting", err)
		}
		if loaded {
			delay = lo // it was healthy for a while: start over
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
		delay = min(delay*2, hi)
	}
	return nil
}

// listenOnce runs one LISTEN connection until it fails or ctx is done. It
// reports whether the connection got as far as loading the policy.
//
// One goroutine reads notifications and only marks the policy dirty; this
// one reloads. A burst of notifications (a bulk change, many binds) is
// merged: after the first, it waits the coalesce interval for the rest, then
// reloads once, and a notification that arrives during a reload gives one
// more. The reload also runs every watchResync with no notification, a
// safety net for a connection that stopped delivering without failing
// (a proxy that dropped it silently): the policy is then at most that old.
func (e *Enforcer) listenOnce(ctx context.Context) (loaded bool, err error) {
	pc, err := e.pool.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("acquire a connection: %w", err)
	}
	// The listener holds its connection for as long as the pod runs, so it
	// leaves the pool rather than taking one of its slots for good.
	conn := pc.Hijack()
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	defer e.sync.listenerPID.Store(0)

	if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{PolicyChannel}.Sanitize()); err != nil {
		return false, fmt.Errorf("listen: %w", err)
	}
	// After LISTEN, so a change committed from here on notifies this
	// connection and one committed before is in what the reload reads.
	if err := e.LoadPolicy(); err != nil {
		return false, err
	}
	e.sync.reloads.Add(1)
	e.sync.listenerPID.Store(int64(conn.PgConn().PID()))

	rctx, stop := context.WithCancel(ctx)
	dirty := make(chan struct{}, 1)
	readErr := make(chan error, 1)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			n, err := conn.WaitForNotification(rctx)
			if err != nil {
				readErr <- fmt.Errorf("wait for a notification: %w", err)
				return
			}
			e.sync.notified.Add(1)
			e.sync.lastPayload.Store(n.Payload)
			select {
			case dirty <- struct{}{}:
			default: // already marked
			}
		}
	}()
	// The reader must be gone before the deferred Close touches the conn.
	defer func() { stop(); <-readDone }()

	coalesce, resync := e.sync.coalesce, e.sync.resync
	if coalesce <= 0 {
		coalesce = watchCoalesce
	}
	if resync <= 0 {
		resync = watchResync
	}
	tick := time.NewTicker(resync)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case err := <-readErr:
			return true, err
		case <-tick.C:
		case <-dirty:
			select { // let the rest of a burst arrive
			case <-time.After(coalesce):
			case <-ctx.Done():
				return true, ctx.Err()
			}
			select {
			case <-dirty:
			default:
			}
		}
		seen, _ := e.sync.lastPayload.Load().(string)
		if err := e.LoadPolicy(); err != nil {
			return true, err
		}
		e.sync.reloads.Add(1)
		e.sync.reloadedPayload.Store(seen)
	}
}
