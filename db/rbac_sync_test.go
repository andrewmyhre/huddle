package db

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/casbin/casbin/v2/model"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Policy sync across pods (IMM-2194): see rbac_sync.go.

// syncWait bounds every wait for a change to reach another enforcer. A
// notification takes milliseconds, so this only ever matters on failure.
const syncWait = 10 * time.Second

// eventually polls cond until it holds or syncWait passes.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(syncWait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("after %v: %s", syncWait, what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// watch starts e's WatchPolicy on its own pool's database and returns once
// the listener is up and has loaded. It stops it when the test ends, before
// the pool closes (cleanups run last in, first out).
func watch(t *testing.T, e *Enforcer) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = e.WatchPolicy(ctx, nil)
	}()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, "the policy listener never came up", func() bool { return e.sync.listenerPID.Load() != 0 })
}

// pod is an enforcer on a pool of its own over the shared database, as a
// second API pod would be.
func pod(t *testing.T, cfg *pgxpool.Config) *Enforcer {
	t.Helper()
	return mustEnforcer(t, testPool(t, cfg), "")
}

func hasBinding(t *testing.T, e *Enforcer, sub, role, dom string) bool {
	t.Helper()
	ok, err := e.HasGroupingPolicy(sub, role, dom)
	if err != nil {
		t.Fatalf("HasGroupingPolicy: %v", err)
	}
	return ok
}

// settle sends a notification of its own on the policy channel and waits
// until reader has reloaded for it. Notifications reach a connection in
// commit order, so a change committed before the call has been reloaded when
// it returns, and the wait is for an event that happens whether or not the
// change itself notified. That keeps the assertion after it a plain one: if
// the change was never announced, the reader simply does not have it.
func settle(t *testing.T, pool *pgxpool.Pool, reader *Enforcer) {
	t.Helper()
	mark := fmt.Sprintf("barrier-%d", time.Now().UnixNano())
	if _, err := pool.Exec(context.Background(), `SELECT pg_notify($1, $2)`, PolicyChannel, mark); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the watcher never reloaded for the barrier notification", func() bool {
		p, _ := reader.sync.reloadedPayload.Load().(string)
		return p == mark
	})
}

// A binding written through one pod is seen by another pod's Enforce, and so
// is its removal. A third pod that does not watch never sees either, so the
// visibility is the listener's doing and not a shared structure.
func TestPolicyChangeReachesAnotherPod(t *testing.T) {
	t.Parallel()
	cfg := testMigrated(t)
	pool := testPool(t, cfg)
	writer, reader, deaf := mustEnforcer(t, pool, ""), pod(t, cfg), pod(t, cfg)
	watch(t, reader)
	f := newOrgFixture(t)

	perm := flatten("Contributor")[0]
	enforce := func(e *Enforcer) bool {
		t.Helper()
		ok, err := e.Enforce(subUser, f.orgA, perm.resource, perm.action)
		if err != nil {
			t.Fatalf("Enforce: %v", err)
		}
		return ok
	}
	if enforce(reader) {
		t.Fatal("the reader allows the action before any binding exists; the control is broken")
	}
	before := reader.sync.notified.Load()
	if _, err := writer.AddGroupingPolicy(subUser, "Contributor", f.orgA); err != nil {
		t.Fatal(err)
	}
	settle(t, pool, reader)
	if got := reader.sync.notified.Load() - before; got < 2 {
		t.Errorf("the reader received %d notifications for a write and a barrier, want at least 2: the write announced nothing", got)
	}
	if !enforce(reader) {
		t.Error("the binding written through another pod does not allow the action here")
	}
	if enforce(deaf) {
		t.Error("a pod that does not watch sees the binding, so the test shows nothing about the listener")
	}

	before = reader.sync.notified.Load()
	if _, err := writer.RemoveGroupingPolicy(subUser, "Contributor", f.orgA); err != nil {
		t.Fatal(err)
	}
	settle(t, pool, reader)
	if got := reader.sync.notified.Load() - before; got < 2 {
		t.Errorf("the reader received %d notifications for a removal and a barrier, want at least 2", got)
	}
	if enforce(reader) {
		t.Error("the revoked binding is still effective here")
	}
}

// The listener's connection is dropped, a binding is written while it is
// down, and the pod has it once it reconnects: a notification sent while the
// listener was away is lost, so the reconnect has to reload.
func TestPolicyWatchReloadsAfterReconnect(t *testing.T) {
	t.Parallel()
	cfg := testMigrated(t)
	pool := testPool(t, cfg)
	writer := mustEnforcer(t, pool, "")
	reader := pod(t, cfg)
	reader.sync.backoffMin, reader.sync.backoffMax = 2*time.Second, 2*time.Second
	watch(t, reader)
	f := newOrgFixture(t)
	first := reader.sync.listenerPID.Load()

	var terminated bool
	if err := pool.QueryRow(context.Background(), `SELECT pg_terminate_backend($1)`, first).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate the listener's backend %d: %v, %v", first, terminated, err)
	}
	eventually(t, "the listener never noticed its connection was dropped", func() bool { return reader.sync.listenerPID.Load() == 0 })

	if _, err := writer.AddGroupingPolicy(subUser, "Contributor", f.orgA); err != nil {
		t.Fatal(err)
	}
	// The listener is down for the reconnect delay, so the write has had no
	// notification to arrive on.
	if hasBinding(t, reader, subUser, "Contributor", f.orgA) {
		t.Fatal("the reader has the binding while its listener is down; the test cannot show the reconnect reload")
	}
	// The pid is stored once the connection is back and has loaded.
	eventually(t, "the listener never reconnected", func() bool {
		now := reader.sync.listenerPID.Load()
		return now != 0 && now != first
	})
	if !hasBinding(t, reader, subUser, "Contributor", f.orgA) {
		t.Error("the binding written while the listener was down is missing after the reconnect")
	}
}

// A burst of notifications is one reload, not one each.
func TestNotificationBurstIsMergedIntoFewReloads(t *testing.T) {
	t.Parallel()
	cfg := testMigrated(t)
	pool := testPool(t, cfg)
	reader := pod(t, cfg)
	watch(t, reader)
	const burst = 100
	reloads, notified := reader.sync.reloads.Load(), reader.sync.notified.Load()
	// Distinct payloads in one statement: Postgres delivers all of them.
	if _, err := pool.Exec(context.Background(), `SELECT pg_notify($1, i::text) FROM generate_series(1, $2::int) i`, PolicyChannel, burst); err != nil {
		t.Fatal(err)
	}
	settle(t, pool, reader)
	// settle returns at the first reload that covers the barrier; give any
	// reload per notification time to run, so a count taken now is the total.
	time.Sleep(time.Second)
	if got := reader.sync.notified.Load() - notified; got < burst {
		t.Fatalf("the reader received %d of %d notifications; the control is broken", got, burst)
	}
	if got := reader.sync.reloads.Load() - reloads; got > 5 {
		t.Errorf("%d notifications caused %d reloads, want a handful", burst, got)
	}
}

// A listener that stopped hearing without failing is caught by the periodic
// reload: here the trigger is switched off, so no notification can arrive,
// and the pod still has the binding after a few intervals. The wait is a
// fixed one, many times the interval.
func TestSafetyNetReloadCatchesASilentListener(t *testing.T) {
	t.Parallel()
	cfg := testMigrated(t)
	pool := testPool(t, cfg)
	writer := mustEnforcer(t, pool, "")
	reader := pod(t, cfg)
	reader.sync.resync = 500 * time.Millisecond
	watch(t, reader)
	f := newOrgFixture(t)
	if _, err := pool.Exec(context.Background(), `ALTER TABLE casbin_rule DISABLE TRIGGER casbin_rule_changed`); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.AddGroupingPolicy(subUser, "Contributor", f.orgA); err != nil {
		t.Fatal(err)
	}
	if hasBinding(t, reader, subUser, "Contributor", f.orgA) {
		t.Fatal("the reader has the binding at once; the control is broken")
	}
	time.Sleep(3 * time.Second)
	if !hasBinding(t, reader, subUser, "Contributor", f.orgA) {
		t.Error("the periodic reload did not bring in a binding no notification announced")
	}
}

// hungAdapter is a policy store whose read never answers. started is
// closed when the read begins, so a test waits on the read instead of a timer.
type hungAdapter struct {
	release chan struct{}
	started chan struct{}
	once    *sync.Once
}

func (a hungAdapter) LoadPolicy(model.Model) error {
	a.once.Do(func() { close(a.started) })
	<-a.release
	return nil
}
func (a hungAdapter) SavePolicy(model.Model) error                              { return nil }
func (a hungAdapter) AddPolicy(string, string, []string) error                  { return nil }
func (a hungAdapter) RemovePolicy(string, string, []string) error               { return nil }
func (a hungAdapter) RemoveFilteredPolicy(string, string, int, ...string) error { return nil }

// A read of the stored policy that hangs neither stalls Enforce nor lasts
// forever: Core's adapter reads with context.Background(), so the read is
// off the enforcer's lock and bounded here. No database needed.
func TestHungPolicyReadLeavesEnforceResponsive(t *testing.T) {
	t.Parallel()
	e := memEnforcer(t)
	ad := hungAdapter{release: make(chan struct{}), started: make(chan struct{}), once: new(sync.Once)}
	t.Cleanup(func() { close(ad.release) })
	e.e.SetAdapter(ad)
	// The read gives up after loadTimeout. Enforce must answer well before
	// that, so the answer bound (answerBy) is half of it: a mutant that makes
	// Enforce wait for the read answers only after loadTimeout and fails the
	// assertion below. The margin is seconds, not milliseconds, so a loaded
	// runner pausing a goroutine does not trip it.
	const loadTimeout = 2 * time.Second
	const answerBy = loadTimeout / 2
	e.sync.loadTimeout = loadTimeout

	loaded := make(chan error, 1)
	go func() { loaded <- e.LoadPolicy() }()
	select {
	case <-ad.started: // the read is under way
	case <-time.After(10 * time.Second):
		t.Fatal("the policy read never started")
	}
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		for i := 0; i < 20; i++ {
			if _, err := e.Enforce(subUser, Global, "Projects", "Read"); err != nil {
				t.Errorf("Enforce: %v", err)
			}
		}
	}()
	select {
	case <-answered:
	case <-time.After(answerBy):
		t.Fatal("Enforce did not answer while a policy read was hung")
	}
	select {
	case err := <-loaded:
		if err == nil || !strings.Contains(err.Error(), "no answer") {
			t.Errorf("LoadPolicy over a hung store = %v, want a timeout error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("LoadPolicy over a hung store never returned")
	}
	want := wantedPolicies()[0]
	if ok, err := e.HasPolicy(want[0], want[1], want[2], want[3]); err != nil || !ok {
		t.Errorf("the policy after a failed read: HasPolicy%v = %v, %v; want it kept", want, ok, err)
	}
}

// storeAdapter is a policy store held in memory. LoadPolicy takes its
// snapshot at once and then, on its first call only, waits for gate before
// handing it over, so a test can change the policy while a read is under way.
type storeAdapter struct {
	mu    sync.Mutex
	rules [][]string
	calls int
	// inflight and overlap detect two reads of the adapter at once.
	inflight, overlap atomic.Int64
	slow              time.Duration
	gate              chan struct{}
	taken             chan struct{}
}

func (a *storeAdapter) LoadPolicy(m model.Model) error {
	if a.inflight.Add(1) > 1 {
		a.overlap.Add(1)
	}
	defer a.inflight.Add(-1)
	time.Sleep(a.slow)
	a.mu.Lock()
	snap := append([][]string(nil), a.rules...)
	a.calls++
	first := a.calls == 1
	a.mu.Unlock()
	if first && a.gate != nil {
		close(a.taken)
		<-a.gate
	}
	for _, r := range snap {
		if err := m.AddPolicy("p", "p", r); err != nil {
			return err
		}
	}
	return nil
}
func (a *storeAdapter) SavePolicy(model.Model) error { return nil }
func (a *storeAdapter) AddPolicy(_, _ string, r []string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rules = append(a.rules, r)
	return nil
}
func (a *storeAdapter) RemovePolicy(_, _ string, r []string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, x := range a.rules {
		if strings.Join(x, "|") == strings.Join(r, "|") {
			a.rules = append(a.rules[:i:i], a.rules[i+1:]...)
			break
		}
	}
	return nil
}
func (a *storeAdapter) RemoveFilteredPolicy(string, string, int, ...string) error { return nil }

func storeOf(t *testing.T) (*Enforcer, *storeAdapter) {
	t.Helper()
	e := memEnforcer(t)
	ad := &storeAdapter{gate: make(chan struct{}), taken: make(chan struct{})}
	rules, err := e.GetPolicy()
	if err != nil {
		t.Fatal(err)
	}
	ad.rules = rules
	e.e.SetAdapter(ad)
	return e, ad
}

// A revoke made while a read of the stored policy is under way is not undone
// by the rules that read returned: the swap sees the local write and reads
// again. No database needed.
func TestRevokeDuringAReadIsNotUndone(t *testing.T) {
	t.Parallel()
	e, ad := storeOf(t)
	want := wantedPolicies()[0]
	loaded := make(chan error, 1)
	go func() { loaded <- e.LoadPolicy() }()
	<-ad.taken // the read has its snapshot, which still holds the rule
	if removed, err := e.RemovePolicy(want[0], want[1], want[2], want[3]); err != nil || !removed {
		t.Fatalf("RemovePolicy = %v, %v", removed, err)
	}
	close(ad.gate)
	if err := <-loaded; err != nil {
		t.Fatalf("LoadPolicy: %v", err)
	}
	if ok, err := e.HasPolicy(want[0], want[1], want[2], want[3]); err != nil || ok {
		t.Errorf("the revoked rule is back after the reload: HasPolicy = %v, %v", ok, err)
	}
}

// Reloads from the listener, Atomically and ReloadBindings can overlap, and
// core's adapter sets a field on every read with no lock: the reads must not
// run at once. No database needed (and `go test -race` has nothing to flag).
func TestPolicyReadsDoNotOverlap(t *testing.T) {
	t.Parallel()
	e, ad := storeOf(t)
	ad.gate = nil
	ad.slow = 20 * time.Millisecond
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := e.LoadPolicy(); err != nil {
				t.Errorf("LoadPolicy: %v", err)
			}
		}()
	}
	wg.Wait()
	if n := ad.overlap.Load(); n != 0 {
		t.Errorf("%d reads of the adapter overlapped another", n)
	}
}

// An older read that finishes after a newer one was swapped in does not
// replace it: reads are numbered in the order the adapter served them.
func TestOlderReadDoesNotReplaceANewerOne(t *testing.T) {
	t.Parallel()
	e, ad := storeOf(t)
	ad.gate = nil
	want := wantedPolicies()[0]
	paused, release := make(chan struct{}), make(chan struct{})
	e.sync.beforeSwap = func(seq uint64) {
		if seq == 1 {
			close(paused)
			<-release
		}
	}
	first := make(chan error, 1)
	go func() { first <- e.LoadPolicy() }() // read 1: the store still holds the rule
	<-paused
	// The store changes behind the enforcer's back (another pod), then read 2 swaps in.
	ad.mu.Lock()
	for i, r := range ad.rules {
		if strings.Join(r, "|") == strings.Join(want, "|") {
			ad.rules = append(ad.rules[:i:i], ad.rules[i+1:]...)
			break
		}
	}
	ad.mu.Unlock()
	if err := e.LoadPolicy(); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if ok, err := e.HasPolicy(want[0], want[1], want[2], want[3]); err != nil || ok {
		t.Errorf("an older read replaced a newer one: HasPolicy = %v, %v", ok, err)
	}
}

// Enforce never sees a half-loaded policy: while reloads run back to back,
// a rule the store always holds is always there.
func TestReloadNeverShowsAHalfLoadedPolicy(t *testing.T) {
	t.Parallel()
	e, ad := storeOf(t)
	ad.gate = nil
	want := wantedPolicies()[0]
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var missing atomic.Int64
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if ok, _ := e.HasPolicy(want[0], want[1], want[2], want[3]); !ok {
					missing.Add(1)
				}
			}
		}()
	}
	for i := 0; i < 300; i++ {
		if err := e.LoadPolicy(); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
	if n := missing.Load(); n != 0 {
		t.Errorf("a rule the store always holds was missing %d times during reloads", n)
	}
}

// A compound change whose lock transaction died is an error, not a success.
func TestAtomicallyReportsALostLock(t *testing.T) {
	t.Parallel()
	cfg := testMigrated(t)
	pool := testPool(t, cfg)
	a := mustEnforcer(t, pool, "")
	err := a.Atomically(func() error {
		ctx := context.Background()
		if _, err := pool.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype = 'advisory' AND granted AND pid <> pg_backend_pid() AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`); err != nil {
			return err
		}
		// pg_locks is server-wide and the tests share a server, so both
		// queries name this test's own database. Wait until the backend is
		// gone, so the check cannot beat it.
		for i := 0; i < 500; i++ {
			var held int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&held); err != nil {
				return err
			}
			if held == 0 {
				return nil
			}
			time.Sleep(10 * time.Millisecond)
		}
		return errors.New("the lock backend never went away")
	})
	if !errors.Is(err, ErrBindingLock) {
		t.Errorf("Atomically after its lock was lost = %v, want ErrBindingLock", err)
	}
}

// Two compound binding changes in two pods do not overlap: the advisory
// lock holds the second until the first returns.
func TestAtomicallyExcludesOtherPods(t *testing.T) {
	t.Parallel()
	cfg := testMigrated(t)
	a, b := pod(t, cfg), pod(t, cfg)
	inA, release := make(chan struct{}), make(chan struct{})
	doneA, doneB := make(chan error, 1), make(chan error, 1)
	go func() {
		doneA <- a.Atomically(func() error {
			close(inA)
			<-release
			return nil
		})
	}()
	<-inA
	var bRan atomic.Bool
	go func() {
		doneB <- b.Atomically(func() error {
			bRan.Store(true)
			return nil
		})
	}()
	// The wait is the measurement: the claim is that the other pod's change
	// does not start, so a poll that returns at the first sign would not do.
	time.Sleep(500 * time.Millisecond)
	if bRan.Load() {
		t.Error("a compound change ran in one pod while another pod held the binding lock")
	}
	close(release)
	for name, done := range map[string]chan error{"first": doneA, "second": doneB} {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s Atomically: %v", name, err)
			}
		case <-time.After(syncWait):
			t.Fatalf("the %s Atomically never returned", name)
		}
	}
	if !bRan.Load() {
		t.Error("the second pod's change never ran after the first returned")
	}
}

// A compound change reads the stored policy, not what its pod last heard:
// the pod that held the lock before may have written after.
func TestAtomicallyReadsTheStoredPolicy(t *testing.T) {
	t.Parallel()
	cfg := testMigrated(t)
	a, b := pod(t, cfg), pod(t, cfg) // neither watches
	f := newOrgFixture(t)
	if _, err := a.AddGroupingPolicy(subUser, "Contributor", f.orgA); err != nil {
		t.Fatal(err)
	}
	if hasBinding(t, b, subUser, "Contributor", f.orgA) {
		t.Fatal("the other pod already has the binding, so the test shows nothing about the reload")
	}
	var saw bool
	if err := b.Atomically(func() error {
		saw = hasBinding(t, b, subUser, "Contributor", f.orgA)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !saw {
		t.Error("a compound change did not see a binding another pod had stored")
	}
}

func TestWatchPolicyNeedsADatabase(t *testing.T) {
	t.Parallel()
	if err := memEnforcer(t).WatchPolicy(context.Background(), nil); err == nil {
		t.Error("WatchPolicy on an enforcer with no database returned nil, want an error")
	}
}

// policyListener is a connection that LISTENs on the policy channel, and on a
// barrier channel the test sends on to mark where a step ends. Notifications
// reach one connection in commit order, so everything a step committed comes
// before the barrier sent after it: counting up to the barrier needs no
// sleep and cannot miss a late delivery.
type policyListener struct {
	pool *pgxpool.Pool
	got  chan string
	n    atomic.Int64
}

func listenToPolicy(t *testing.T, cfg *pgxpool.Config, pool *pgxpool.Pool) *policyListener {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := pgx.ConnectConfig(ctx, cfg.ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range []string{PolicyChannel, "test_barrier"} {
		if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{ch}.Sanitize()); err != nil {
			t.Fatal(err)
		}
	}
	l := &policyListener{pool: pool, got: make(chan string, 1024)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			n, err := conn.WaitForNotification(ctx)
			if err != nil {
				return
			}
			l.got <- n.Channel + ":" + n.Payload
		}
	}()
	t.Cleanup(func() { cancel(); <-done; _ = conn.Close(context.Background()) })
	return l
}

// during runs step and returns how many policy notifications it caused.
func (l *policyListener) during(t *testing.T, step func()) int {
	t.Helper()
	step()
	mark := fmt.Sprintf("%d", l.n.Add(1))
	if _, err := l.pool.Exec(context.Background(), `SELECT pg_notify('test_barrier', $1)`, mark); err != nil {
		t.Fatal(err)
	}
	count := 0
	timeout := time.After(syncWait)
	for {
		select {
		case m := <-l.got:
			switch {
			case m == "test_barrier:"+mark:
				return count
			case strings.HasPrefix(m, PolicyChannel+":"):
				count++
			}
		case <-timeout:
			t.Fatalf("the barrier %s never arrived", mark)
		}
	}
}

// A notification is sent only when the change commits.
func TestPolicyNotifiesOnlyOnCommit(t *testing.T) {
	t.Parallel()
	cfg := testMigrated(t)
	pool := testPool(t, cfg)
	l := listenToPolicy(t, cfg, pool)
	ctx := context.Background()
	insert := `INSERT INTO casbin_rule (ptype, v0, v1, v2) VALUES ('g', 'sync-user', 'Contributor', 'org:x')`

	if n := l.during(t, func() {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, insert); err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}); n != 0 {
		t.Errorf("a rolled back change sent %d notifications, want 0", n)
	}
	if n := l.during(t, func() {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, insert); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}); n != 1 {
		t.Errorf("a committed change sent %d notifications, want 1", n)
	}
}

// policyWriteSite is one way the stored policy changes, with the methods and
// queries it stands for, so the completeness test can tell which writes the
// register covers.
type policyWriteSite struct {
	name    string
	methods []string // Enforcer methods
	queries []string // db/query names that write casbin_rule
	// run makes the change, after setup (whose own changes are not counted).
	setup func(t *testing.T, e *Enforcer, pool *pgxpool.Pool)
	run   func(t *testing.T, e *Enforcer, pool *pgxpool.Pool)
}

func policyWriteSites() []policyWriteSite {
	f := func(t *testing.T) orgFixture { return newOrgFixture(t) }
	bindOwner := func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
		t.Helper()
		for _, g := range [][3]string{{subAdmin, AdminRole, Global}, {subAdmin, OrganizationOwnerRole, f(t).orgA}, {subUser, "Contributor", f(t).orgA}} {
			if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
				t.Fatal(err)
			}
		}
	}
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	rule := func(sub string) sqlc.DeleteCasbinRuleParams {
		return sqlc.DeleteCasbinRuleParams{Ptype: "g", V0: text(sub), V1: text("Contributor"), V2: text("org:x")}
	}
	return []policyWriteSite{
		{name: "AddPolicy", methods: []string{"AddPolicy"}, run: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
			_, err := e.AddPolicy("Nobody", "Projects", "Read", Global)
			must(t, err)
		}},
		{name: "RemovePolicy", methods: []string{"RemovePolicy"},
			setup: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
				_, err := e.AddPolicy("Nobody", "Projects", "Read", Global)
				must(t, err)
			},
			run: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
				_, err := e.RemovePolicy("Nobody", "Projects", "Read", Global)
				must(t, err)
			}},
		{name: "AddGroupingPolicy", methods: []string{"AddGroupingPolicy"}, run: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
			_, err := e.AddGroupingPolicy("sync-user", "Contributor", f(t).orgA)
			must(t, err)
		}},
		{name: "RemoveGroupingPolicy", methods: []string{"RemoveGroupingPolicy"},
			setup: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
				_, err := e.AddGroupingPolicy("sync-user", "Contributor", f(t).orgA)
				must(t, err)
			},
			run: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
				_, err := e.RemoveGroupingPolicy("sync-user", "Contributor", f(t).orgA)
				must(t, err)
			}},
		{name: "RemoveFilteredGroupingPolicy", methods: []string{"RemoveFilteredGroupingPolicy"},
			setup: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
				_, err := e.AddGroupingPolicy("sync-user", "Contributor", f(t).orgA)
				must(t, err)
			},
			run: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
				_, err := e.RemoveFilteredGroupingPolicy(0, "sync-user")
				must(t, err)
			}},
		{name: "Bind", setup: bindOwner, run: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
			_, err := Bind(e, subAdmin, f(t).onlyA, "sync-user", "Contributor")
			must(t, err)
		}},
		{name: "Unbind", setup: bindOwner, run: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
			_, err := Unbind(e, subAdmin, f(t).onlyA, subUser, "Contributor")
			must(t, err)
		}},
		{name: "Revoke", setup: bindOwner, run: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
			must(t, Revoke(e, subUser, "Contributor", f(t).orgA))
		}},
		{name: "RemoveProjectBindings", setup: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
			_, err := e.AddGroupingPolicy(subUser, "Contributor", projA1)
			must(t, err)
		},
			run: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) { must(t, RemoveProjectBindings(e, projA1)) }},
		{name: "RemoveOrganizationBindings", setup: bindOwner, run: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
			must(t, RemoveOrganizationBindings(e, f(t).orgA))
		}},
		{name: "ClaimFirstAdmin", run: func(t *testing.T, e *Enforcer, pool *pgxpool.Pool) {
			won, err := Bootstrap{Pool: pool, Enforcer: e}.ClaimFirstAdmin(context.Background(), "300000000000000000099")
			if err != nil || !won {
				t.Fatalf("ClaimFirstAdmin = %v, %v; want it won", won, err)
			}
		}},
		{name: "CreateOrganizationWithOwner", queries: []string{"InsertCasbinRule"}, run: func(t *testing.T, _ *Enforcer, pool *pgxpool.Pool) {
			_, err := OrganizationStore{Queries: sqlc.New(pool), Pool: pool}.CreateOrganizationWithOwner(context.Background(),
				sqlc.CreateOrganizationParams{ID: testUUID(t, "c0000000-0000-4000-8000-0000000000c0"), Slug: "sync-co", Name: "Sync", CreatedBy: "u1"}, "sync-owner")
			must(t, err)
		}},
		{name: "DeleteOrganizationWithBindings", queries: []string{"DeleteOrganizationBindings"},
			setup: func(t *testing.T, _ *Enforcer, pool *pgxpool.Pool) {
				ctx := context.Background()
				q := sqlc.New(pool)
				id := testUUID(t, "c1000000-0000-4000-8000-0000000000c1")
				_, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: id, Slug: "sync-doomed", Name: "Doomed", CreatedBy: "u1"})
				must(t, err)
				must(t, q.InsertCasbinRule(ctx, sqlc.InsertCasbinRuleParams{Ptype: "g", V0: text("u1"), V1: text(OrganizationOwnerRole), V2: text(OrganizationDomain(id))}))
			},
			run: func(t *testing.T, _ *Enforcer, pool *pgxpool.Pool) {
				id := testUUID(t, "c1000000-0000-4000-8000-0000000000c1")
				n, err := OrganizationStore{Queries: sqlc.New(pool), Pool: pool}.DeleteOrganizationWithBindings(context.Background(), id)
				if err != nil || n != 1 {
					t.Fatalf("DeleteOrganizationWithBindings = %d, %v; want 1", n, err)
				}
			}},
		{name: "InsertCasbinRule", queries: []string{"InsertCasbinRule"}, run: func(t *testing.T, _ *Enforcer, pool *pgxpool.Pool) {
			must(t, sqlc.New(pool).InsertCasbinRule(context.Background(), sqlc.InsertCasbinRuleParams{Ptype: "g", V0: text("q-user"), V1: text("Contributor"), V2: text("org:x")}))
		}},
		{name: "DeleteCasbinRule", queries: []string{"DeleteCasbinRule"},
			setup: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
				_, err := e.AddGroupingPolicy("q-user", "Contributor", "org:x")
				must(t, err)
			},
			run: func(t *testing.T, _ *Enforcer, pool *pgxpool.Pool) {
				must(t, sqlc.New(pool).DeleteCasbinRule(context.Background(), rule("q-user")))
			}},
		{name: "DeleteCasbinRulesFiltered", queries: []string{"DeleteCasbinRulesFiltered"},
			setup: func(t *testing.T, e *Enforcer, _ *pgxpool.Pool) {
				_, err := e.AddGroupingPolicy("q-user", "Contributor", "org:x")
				must(t, err)
			},
			run: func(t *testing.T, _ *Enforcer, pool *pgxpool.Pool) {
				must(t, sqlc.New(pool).DeleteCasbinRulesFiltered(context.Background(), sqlc.DeleteCasbinRulesFilteredParams{Ptype: "g", F0: text("q-user")}))
			}},
		{name: "DeleteAllCasbinRules", queries: []string{"DeleteAllCasbinRules"}, run: func(t *testing.T, _ *Enforcer, pool *pgxpool.Pool) {
			must(t, sqlc.New(pool).DeleteAllCasbinRules(context.Background()))
		}},
		{name: "UPDATE by hand", run: func(t *testing.T, _ *Enforcer, pool *pgxpool.Pool) {
			_, err := pool.Exec(context.Background(), `UPDATE casbin_rule SET v2 = v2 WHERE ptype = 'p' AND id = (SELECT min(id) FROM casbin_rule)`)
			must(t, err)
		}},
		{name: "TRUNCATE by hand", run: func(t *testing.T, _ *Enforcer, pool *pgxpool.Pool) {
			_, err := pool.Exec(context.Background(), `TRUNCATE casbin_rule`)
			must(t, err)
		}},
	}
}

// text is a non-null pgtype.Text.
func text(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }

// Every way the policy is written notifies the other pods: the table does it,
// so this is a register of the sites and a check of each, the pattern of
// server.TestListingWriteSitesWakeTheStreams.
func TestPolicyWriteSitesNotify(t *testing.T) {
	t.Parallel()
	for _, site := range policyWriteSites() {
		t.Run(site.name, func(t *testing.T) {
			t.Parallel()
			cfg := testMigrated(t)
			pool := testPool(t, cfg)
			seedDefaultOrganization(t, pool)
			e := mustEnforcer(t, pool, "")
			l := listenToPolicy(t, cfg, pool)
			if site.setup != nil {
				site.setup(t, e, pool)
			}
			if n := l.during(t, func() { site.run(t, e, pool) }); n == 0 {
				t.Errorf("%s changed the stored policy and sent no notification", site.name)
			}
		})
	}
}

// NewEnforcer's reconcile removes a stale rule, which notifies like any write.
func TestReconcileNotifies(t *testing.T) {
	t.Parallel()
	cfg := testMigrated(t)
	pool := testPool(t, cfg)
	first := mustEnforcer(t, pool, "")
	if _, err := first.AddPolicy("Stale", "Projects", "Read", Global); err != nil {
		t.Fatal(err)
	}
	l := listenToPolicy(t, cfg, pool)
	if n := l.during(t, func() { mustEnforcer(t, pool, "") }); n == 0 {
		t.Error("a start that removed a stale role definition sent no notification")
	}
}

// The register above covers every Enforcer method that changes the policy,
// every query that writes casbin_rule, and no Go source outside the generated
// queries writes casbin_rule in SQL of its own. A new write site that is not
// in the register fails here, so it is seen in review.
func TestPolicyWriteSiteRegisterIsComplete(t *testing.T) {
	t.Parallel()
	methods, queries := map[string]bool{}, map[string]bool{}
	for _, s := range policyWriteSites() {
		for _, m := range s.methods {
			methods[m] = true
		}
		for _, q := range s.queries {
			queries[q] = true
		}
	}

	// Enforcer methods that write: the exported ones named for a change.
	typ := reflect.TypeOf(&Enforcer{})
	writer := regexp.MustCompile(`^(Add|Remove|Delete|Update|Set|Save|Clear)`)
	var found []string
	for i := 0; i < typ.NumMethod(); i++ {
		if name := typ.Method(i).Name; writer.MatchString(name) {
			found = append(found, name)
			if !methods[name] {
				t.Errorf("Enforcer.%s looks like a policy write and is not in policyWriteSites", name)
			}
		}
	}
	if len(found) < 5 {
		t.Errorf("found %d Enforcer write methods, want at least 5; the scan is broken", len(found))
	}

	// Queries: each "-- name:" block in db/query that writes casbin_rule.
	files, err := filepath.Glob("query/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("no db/query files found: %v", err)
	}
	var foundQueries []string
	for _, file := range files {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, block := range strings.Split(string(src), "-- name: ")[1:] {
			name, _, _ := strings.Cut(block, " ")
			if casbinWrite.MatchString(block) {
				foundQueries = append(foundQueries, name)
				if !queries[name] {
					t.Errorf("query %s (%s) writes casbin_rule and is not in policyWriteSites", name, file)
				}
			}
		}
	}
	if len(foundQueries) < 5 {
		t.Errorf("found %d queries that write casbin_rule (%v), want at least 5; the scan is broken", len(foundQueries), foundQueries)
	}

	// Go source: SQL of its own that writes casbin_rule. The generated
	// queries are the register's queries above; anything else is new.
	var goSites []string
	err = filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == "node_modules" || n == ".git" || path == filepath.Join("..", "db", "sqlc") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if casbinWrite.Match(src) {
			goSites = append(goSites, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(goSites) != 0 {
		t.Errorf("Go source writes casbin_rule in SQL of its own: %v; add each to policyWriteSites", goSites)
	}
	// The control: the generated code does hold such SQL, so the pattern can match.
	gen, err := os.ReadFile("sqlc/casbin.sql.go")
	if err != nil || !casbinWrite.Match(gen) {
		t.Errorf("the scan pattern does not match the generated casbin queries (%v); the Go source scan proves nothing", err)
	}
}

// casbinWrite matches SQL that changes casbin_rule.
var casbinWrite = regexp.MustCompile(`(?i)(INSERT\s+INTO|UPDATE|DELETE\s+FROM|TRUNCATE(\s+TABLE)?)\s+casbin_rule\b`)
