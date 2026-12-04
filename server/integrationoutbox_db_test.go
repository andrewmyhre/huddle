package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/outbox"
)

// The integration outbox over the real test Postgres (IMM-2998): the trigger
// that writes it in the status transaction, the worker's claim, the sweeper
// and retention. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).

type outboxFixture struct {
	pool    *pgxpool.Pool
	q       *sqlc.Queries
	org     pgtype.UUID
	project pgtype.UUID
}

func newOutboxFixture(t *testing.T) *outboxFixture {
	t.Helper()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	org, _ := newUUID()
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "ob-" + uuidString(org)[:8], Name: "Outbox", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	project, _ := newUUID()
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "ob-" + uuidString(project)[:8], Name: "Outbox", CreatedBy: testSub, OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	return &outboxFixture{pool: pool, q: q, org: org, project: project}
}

func (f *outboxFixture) session(t *testing.T, title, status string) sqlc.Session {
	t.Helper()
	id, _ := newUUID()
	s, err := f.q.CreateSession(context.Background(), sqlc.CreateSessionParams{
		ID: id, ProjectID: f.project, CreatedBy: testSub, Title: title, HarnessKind: "claude-agent-sdk",
		ProviderName: "p", Model: "m", Status: status,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (f *outboxFixture) rows(t *testing.T) []sqlc.IntegrationOutbox {
	t.Helper()
	r, err := f.pool.Query(context.Background(), `SELECT id, organization_id, project_id, session_id, kind, actor_user_id, payload, created_at, delivered_at, attempts, next_attempt_at, locked_until, last_error, dead_at FROM integration_outbox WHERE organization_id = $1 ORDER BY id`, f.org)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var out []sqlc.IntegrationOutbox
	for r.Next() {
		var o sqlc.IntegrationOutbox
		if err := r.Scan(&o.ID, &o.OrganizationID, &o.ProjectID, &o.SessionID, &o.Kind, &o.ActorUserID, &o.Payload, &o.CreatedAt, &o.DeliveredAt, &o.Attempts, &o.NextAttemptAt, &o.LockedUntil, &o.LastError, &o.DeadAt); err != nil {
			t.Fatal(err)
		}
		out = append(out, o)
	}
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *outboxFixture) enqueue(t *testing.T, now time.Time) sqlc.IntegrationOutbox {
	t.Helper()
	o, err := f.q.EnqueueIntegrationOutbox(context.Background(), sqlc.EnqueueIntegrationOutboxParams{
		OrganizationID: f.org, Kind: "session_finished", Payload: []byte(`{}`), Now: pgtype.Timestamptz{Time: now, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// fakeOutboxNotifier counts deliveries per kind and can fail or block.
type fakeOutboxNotifier struct {
	calls   atomic.Int32
	err     error
	block   chan struct{} // when set, Notify waits on it
	entered chan struct{} // signalled when Notify starts
	got     chan integrations.Notification
}

func (n *fakeOutboxNotifier) Notify(_ context.Context, _ integrations.Host, _ integrations.Config, note integrations.Notification) error {
	n.calls.Add(1)
	if n.got != nil {
		n.got <- note
	}
	if n.entered != nil {
		n.entered <- struct{}{}
	}
	if n.block != nil {
		<-n.block
	}
	return n.err
}

type fakeOutboxHost struct{}

func (fakeOutboxHost) Open([]byte) (map[string]string, error) { return nil, nil }
func (fakeOutboxHost) Audit(string, string) error             { return nil }
func (fakeOutboxHost) HTTP() *http.Client                     { return nil }

type fixedTargets []outbox.Target

func (f fixedTargets) For(context.Context, string) ([]outbox.Target, error) { return f, nil }

func targetsOf(n integrations.Notifier, secrets map[string]string) fixedTargets {
	return fixedTargets{{Kind: "slack", Notifier: n, Host: fakeOutboxHost{}, Config: integrations.Config{Secrets: secrets}}}
}

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// The row is written in the status change's transaction: a rolled-back status
// leaves none, a committed one leaves exactly one, with a payload of ids, the
// status and a cut title and nothing else.
func TestOutboxIsWrittenInTheStatusTransaction(t *testing.T) {
	t.Parallel()
	f := newOutboxFixture(t)
	ctx := context.Background()
	long := strings.Repeat("t", 150)
	s := f.session(t, long, SessionRunning)

	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqlc.New(tx).SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: s.ID, Generation: s.Generation, Status: SessionIdle}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if rows := f.rows(t); len(rows) != 0 {
		t.Fatalf("a rolled-back status left %d outbox rows", len(rows))
	}

	if _, err := f.q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: s.ID, Generation: s.Generation, Status: SessionIdle}); err != nil {
		t.Fatal(err)
	}
	rows := f.rows(t)
	if len(rows) != 1 || rows[0].Kind != "session_finished" || rows[0].OrganizationID != f.org || rows[0].ProjectID != f.project || rows[0].SessionID != s.ID || rows[0].ActorUserID.String != testSub {
		t.Fatalf("committed idle: %+v", rows)
	}
	var payload map[string]any
	if err := json.Unmarshal(rows[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload) != 6 || payload["unattended"] != false || payload["single_reply"] != false || payload["status"] != "idle" || payload["session_id"] != uuidString(s.ID) || payload["project_id"] != uuidString(f.project) || payload["title"] != long[:100] {
		t.Errorf("payload = %v, want session_id, project_id, status, a 100 character title and the two flags only", payload)
	}

	// The same status again, a running session, a stop and a sub-agent are not news.
	for _, st := range []string{SessionIdle, SessionRunning, SessionStopped, SessionInterrupted} {
		if _, err := f.q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: s.ID, Generation: s.Generation, Status: st}); err != nil {
			t.Fatal(err)
		}
	}
	if rows := f.rows(t); len(rows) != 1 {
		t.Errorf("running, stopped, interrupted and a repeated idle added rows: %d", len(rows))
	}
	child := f.session(t, "child", SessionRunning)
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET parent_session_id = $1, parent_tool_call_id = 'tc', depth = 1 WHERE id = $2`, s.ID, child.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: child.ID, Generation: child.Generation, Status: SessionFailed}); err != nil {
		t.Fatal(err)
	}
	if rows := f.rows(t); len(rows) != 1 {
		t.Errorf("a sub-agent's failure added a row: %d", len(rows))
	}

	// A failure is its own kind.
	f2 := f.session(t, "boom", SessionRunning)
	if _, err := f.q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: f2.ID, Generation: f2.Generation, Status: SessionFailed}); err != nil {
		t.Fatal(err)
	}
	if rows := f.rows(t); len(rows) != 2 || rows[1].Kind != "session_failed" {
		t.Errorf("failed: %+v", rows)
	}
}

func TestOutboxWorkerDeliversOnceAndMarksIt(t *testing.T) {
	t.Parallel()
	f := newOutboxFixture(t)
	ctx := context.Background()
	clk := &testClock{t: time.Now()}
	f.enqueue(t, clk.now())
	n := &fakeOutboxNotifier{got: make(chan integrations.Notification, 4)}
	w := &outbox.Worker{Store: f.q, Targets: targetsOf(n, nil), Now: clk.now}
	if got, err := w.RunOnce(ctx); err != nil || got != 1 {
		t.Fatalf("RunOnce = %d, %v", got, err)
	}
	note := <-n.got
	if note.Kind != "session_finished" || note.Subject != "Session finished" {
		t.Errorf("notification = %+v", note)
	}
	rows := f.rows(t)
	if len(rows) != 1 || !rows[0].DeliveredAt.Valid || rows[0].Attempts != 1 || rows[0].LockedUntil.Valid {
		t.Fatalf("row after delivery: %+v", rows)
	}
	if got, _ := w.RunOnce(ctx); got != 0 || n.calls.Load() != 1 {
		t.Errorf("a delivered row was taken again: %d, %d calls", got, n.calls.Load())
	}
}

// With no integration registered yet, a row has no target and is marked
// delivered rather than kept.
func TestOutboxWithNoTargetsMarksDelivered(t *testing.T) {
	t.Parallel()
	f := newOutboxFixture(t)
	clk := &testClock{t: time.Now()}
	f.enqueue(t, clk.now())
	w := &outbox.Worker{Store: f.q, Targets: outbox.NoTargets{}, Now: clk.now}
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rows := f.rows(t); len(rows) != 1 || !rows[0].DeliveredAt.Valid {
		t.Fatalf("row = %+v", rows)
	}
}

// Two workers on one row: the second finds it leased and takes nothing, so
// exactly one delivers. Then twenty rows over two workers racing: each row
// is delivered once.
func TestOutboxTwoWorkersNeverTakeTheSameRow(t *testing.T) {
	t.Parallel()
	f := newOutboxFixture(t)
	ctx := context.Background()
	clk := &testClock{t: time.Now()}
	f.enqueue(t, clk.now())

	a := &fakeOutboxNotifier{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	b := &fakeOutboxNotifier{}
	wa := &outbox.Worker{Store: f.q, Targets: targetsOf(a, nil), Now: clk.now}
	wb := &outbox.Worker{Store: f.q, Targets: targetsOf(b, nil), Now: clk.now}
	done := make(chan int)
	go func() { n, _ := wa.RunOnce(ctx); done <- n }()
	<-a.entered // A holds the row, mid-delivery.
	if n, err := wb.RunOnce(ctx); err != nil || n != 0 {
		t.Fatalf("B took %d rows while A held the only one (%v)", n, err)
	}
	close(a.block)
	if n := <-done; n != 1 {
		t.Fatalf("A took %d rows", n)
	}
	if a.calls.Load()+b.calls.Load() != 1 {
		t.Errorf("deliveries: A %d, B %d, want exactly one in all", a.calls.Load(), b.calls.Load())
	}

	// A race over many rows.
	f2 := newOutboxFixture(t)
	const rowCount = 20
	for i := 0; i < rowCount; i++ {
		f2.enqueue(t, clk.now())
	}
	if _, err := f2.pool.Exec(ctx, `UPDATE integration_outbox SET payload = jsonb_build_object('id', id) WHERE organization_id = $1`, f2.org); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[int64]int{}
	count := func(id int64) { mu.Lock(); seen[id]++; mu.Unlock() }
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := &outbox.Worker{Store: f2.q, Targets: idTargets{count}, Now: clk.now, Batch: 3}
			for round := 0; round < 2*rowCount; round++ { // bounded: a claim that leases nothing would never run dry
				n, err := w.RunOnce(ctx)
				if err != nil {
					t.Error(err)
					return
				}
				if n == 0 {
					return
				}
			}
		}()
	}
	wg.Wait()
	if len(seen) != rowCount {
		t.Fatalf("delivered %d distinct rows, want %d", len(seen), rowCount)
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("row %d delivered %d times", id, n)
		}
	}
}

// A row whose lock another transaction holds is skipped, not waited for: the
// claim returns at once with the rows it can take. This is what lets a second
// pod poll during a rollout without queueing behind the first.
func TestOutboxClaimSkipsLockedRowsWithoutWaiting(t *testing.T) {
	t.Parallel()
	f := newOutboxFixture(t)
	ctx := context.Background()
	clk := &testClock{t: time.Now()}
	locked := f.enqueue(t, clk.now())
	free := f.enqueue(t, clk.now())
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT 1 FROM integration_outbox WHERE id = $1 FOR UPDATE`, locked.ID); err != nil {
		t.Fatal(err)
	}
	n := &fakeOutboxNotifier{}
	w := &outbox.Worker{Store: f.q, Targets: targetsOf(n, nil), Now: clk.now}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	got, err := w.RunOnce(cctx)
	if err != nil || got != 1 {
		t.Fatalf("RunOnce with one row locked = %d, %v; want the free row only, without waiting", got, err)
	}
	for _, r := range f.rows(t) {
		if (r.ID == free.ID) != r.DeliveredAt.Valid {
			t.Errorf("row %d delivered = %v", r.ID, r.DeliveredAt.Valid)
		}
	}
}

// idTargets counts deliveries by the row id the test copied into the payload.
type idTargets struct{ count func(int64) }

func (i idTargets) For(context.Context, string) ([]outbox.Target, error) {
	return []outbox.Target{{Kind: "slack", Notifier: idNotifier{i.count}, Host: fakeOutboxHost{}}}, nil
}

type idNotifier struct{ count func(int64) }

func (n idNotifier) Notify(_ context.Context, _ integrations.Host, _ integrations.Config, note integrations.Notification) error {
	var p struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(note.Body, &p)
	n.count(p.ID)
	return nil
}

// A worker that claims and then dies leaves a lease. Nothing retries the row
// until the lease has run out and the sweeper frees it; then another worker
// delivers it.
func TestOutboxSweeperRetriesACrashedWorkersRow(t *testing.T) {
	t.Parallel()
	f := newOutboxFixture(t)
	ctx := context.Background()
	clk := &testClock{t: time.Now()}
	row := f.enqueue(t, clk.now())

	// The crashed worker: claim, then nothing.
	lease := 5 * time.Minute
	claimed, err := f.q.ClaimIntegrationOutbox(ctx, sqlc.ClaimIntegrationOutboxParams{
		Now: pgtype.Timestamptz{Time: clk.now(), Valid: true}, LeaseUntil: pgtype.Timestamptz{Time: clk.now().Add(lease), Valid: true}, Batch: 10,
	})
	if err != nil || len(claimed) != 1 || claimed[0].ID != row.ID {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}

	n := &fakeOutboxNotifier{}
	w := &outbox.Worker{Store: f.q, Targets: targetsOf(n, nil), Now: clk.now}
	sw := &outbox.Sweeper{Store: f.q, Now: clk.now}

	clk.advance(lease - time.Second) // lease still held
	if err := sw.SweepOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := w.RunOnce(ctx); got != 0 {
		t.Fatalf("a row under a live lease was taken")
	}

	clk.advance(2 * time.Second) // lease expired, but nobody has swept yet
	if got, _ := w.RunOnce(ctx); got != 0 {
		t.Fatalf("an expired lease was taken without the sweeper")
	}
	if err := sw.SweepOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := w.RunOnce(ctx); err != nil || got != 1 || n.calls.Load() != 1 {
		t.Fatalf("after the sweep: took %d, delivered %d (%v)", got, n.calls.Load(), err)
	}
	rows := f.rows(t)
	if !rows[0].DeliveredAt.Valid || rows[0].Attempts != 2 {
		t.Errorf("row = %+v, want delivered on its second attempt (the dead worker's claim counts)", rows[0])
	}
}

// Retries are bounded: a notifier that always fails is called MaxAttempts
// times, at growing intervals, and the row is then dead-lettered.
func TestOutboxRetriesAreBounded(t *testing.T) {
	t.Parallel()
	f := newOutboxFixture(t)
	ctx := context.Background()
	clk := &testClock{t: time.Now()}
	f.enqueue(t, clk.now())
	n := &fakeOutboxNotifier{err: errors.New("token tok-secret-123 refused")}
	w := &outbox.Worker{Store: f.q, Targets: targetsOf(n, map[string]string{"token": "tok-secret-123"}), Now: clk.now}

	for attempt := int32(1); attempt <= outbox.MaxAttempts; attempt++ {
		if got, err := w.RunOnce(ctx); err != nil || got != 1 {
			t.Fatalf("attempt %d: took %d (%v)", attempt, got, err)
		}
		row := f.rows(t)[0]
		if row.Attempts != attempt {
			t.Fatalf("attempts = %d, want %d", row.Attempts, attempt)
		}
		if strings.Contains(row.LastError, "tok-secret-123") || row.LastError == "" {
			t.Fatalf("last_error = %q, want text with the secret removed", row.LastError)
		}
		if attempt < outbox.MaxAttempts {
			if row.DeadAt.Valid {
				t.Fatalf("dead after attempt %d", attempt)
			}
			if wait := row.NextAttemptAt.Time.Sub(clk.now()); wait < outbox.Backoff(attempt)-time.Second || wait > outbox.Backoff(attempt)+time.Second {
				t.Fatalf("attempt %d waits %v, want %v", attempt, wait, outbox.Backoff(attempt))
			}
			// Too early: the backoff has not passed.
			if got, _ := w.RunOnce(ctx); got != 0 {
				t.Fatalf("attempt %d retried before its backoff", attempt)
			}
			clk.advance(outbox.Backoff(attempt) + time.Second)
		}
	}
	row := f.rows(t)[0]
	if !row.DeadAt.Valid || row.DeliveredAt.Valid || row.Attempts != outbox.MaxAttempts {
		t.Fatalf("after the last attempt: %+v", row)
	}
	clk.advance(24 * time.Hour)
	if got, _ := w.RunOnce(ctx); got != 0 || n.calls.Load() != outbox.MaxAttempts {
		t.Errorf("a dead row was taken again: %d, %d calls", got, n.calls.Load())
	}
}

func TestOutboxBackoffDoublesToAnHour(t *testing.T) {
	t.Parallel()
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour}
	for i, w := range want {
		if got := outbox.Backoff(int32(i + 1)); got != w {
			t.Errorf("Backoff(%d) = %v, want %v", i+1, got, w)
		}
	}
}

// A worker that dies on the last attempt must not loop the row for ever: its
// expired lease dead-letters it.
func TestOutboxSweeperDeadLettersACrashOnTheLastAttempt(t *testing.T) {
	t.Parallel()
	f := newOutboxFixture(t)
	ctx := context.Background()
	clk := &testClock{t: time.Now()}
	row := f.enqueue(t, clk.now())
	if _, err := f.pool.Exec(ctx, `UPDATE integration_outbox SET attempts = $1, locked_until = $2 WHERE id = $3`, outbox.MaxAttempts, clk.now().Add(time.Minute), row.ID); err != nil {
		t.Fatal(err)
	}
	clk.advance(2 * time.Minute)
	if err := (&outbox.Sweeper{Store: f.q, Now: clk.now}).SweepOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.rows(t)[0]; !got.DeadAt.Valid || got.LockedUntil.Valid {
		t.Fatalf("row = %+v, want dead-lettered", got)
	}
}

func TestOutboxRetention(t *testing.T) {
	t.Parallel()
	f := newOutboxFixture(t)
	ctx := context.Background()
	now := time.Now()
	mk := func(created, delivered time.Time, dead bool) int64 {
		var id int64
		var del, dd any
		if !delivered.IsZero() {
			del = delivered
		}
		if dead {
			dd = created
		}
		if err := f.pool.QueryRow(ctx, `INSERT INTO integration_outbox (organization_id, kind, payload, created_at, delivered_at, dead_at) VALUES ($1, 'session_failed', '{}', $2, $3, $4) RETURNING id`, f.org, created, del, dd).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	day := 24 * time.Hour
	keepDelivered := mk(now.Add(-10*day), now.Add(-6*day), false)
	dropDelivered := mk(now.Add(-10*day), now.Add(-8*day), false)
	keepWaiting := mk(now.Add(-29*day), time.Time{}, false)
	dropWaiting := mk(now.Add(-31*day), time.Time{}, false)
	keepDead := mk(now.Add(-29*day), time.Time{}, true)
	dropDead := mk(now.Add(-31*day), time.Time{}, true)
	if err := (&outbox.Sweeper{Store: f.q, Now: func() time.Time { return now }}).SweepOnce(ctx); err != nil {
		t.Fatal(err)
	}
	have := map[int64]bool{}
	for _, r := range f.rows(t) {
		have[r.ID] = true
	}
	for id, want := range map[int64]bool{keepDelivered: true, dropDelivered: false, keepWaiting: true, dropWaiting: false, keepDead: true, dropDead: false} {
		if have[id] != want {
			t.Errorf("row %d kept = %v, want %v", id, have[id], want)
		}
	}
}

// A notifier that panics is a failed delivery, not a dead worker.
func TestOutboxPanickingNotifierIsAFailure(t *testing.T) {
	t.Parallel()
	f := newOutboxFixture(t)
	clk := &testClock{t: time.Now()}
	f.enqueue(t, clk.now())
	w := &outbox.Worker{Store: f.q, Targets: targetsOf(panicNotifier{}, nil), Now: clk.now}
	if got, err := w.RunOnce(context.Background()); err != nil || got != 1 {
		t.Fatalf("RunOnce = %d, %v", got, err)
	}
	if row := f.rows(t)[0]; row.DeliveredAt.Valid || !strings.Contains(row.LastError, "panicked") {
		t.Errorf("row = %+v", row)
	}
}

type panicNotifier struct{}

func (panicNotifier) Notify(context.Context, integrations.Host, integrations.Config, integrations.Notification) error {
	panic("boom")
}

// funcNotifier runs fn on each delivery, with the row's payload id.
type funcNotifier struct{ fn func(id int64) error }

func (n funcNotifier) Notify(_ context.Context, _ integrations.Host, _ integrations.Config, note integrations.Notification) error {
	var p struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(note.Body, &p)
	return n.fn(p.ID)
}

// A worker whose lease was taken over cannot mark the row delivered or failed:
// both writes need the lease it holds, so the new holder's state stands.
func TestOutboxWorkerThatLostItsLeaseCannotMarkOrFail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
	}{{"mark delivered", nil}, {"mark failed", errors.New("refused")}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOutboxFixture(t)
			ctx := context.Background()
			clk := &testClock{t: time.Now()}
			row := f.enqueue(t, clk.now())
			takeover := clk.now().Add(time.Hour).Truncate(time.Microsecond)
			n := funcNotifier{fn: func(int64) error {
				// Mid-delivery another worker takes the row over.
				if _, err := f.pool.Exec(ctx, `UPDATE integration_outbox SET locked_until = $1, attempts = attempts + 1 WHERE id = $2`, takeover, row.ID); err != nil {
					t.Error(err)
				}
				return tc.err
			}}
			w := &outbox.Worker{Store: f.q, Targets: targetsOf(n, nil), Now: clk.now}
			if _, err := w.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			got := f.rows(t)[0]
			if got.DeliveredAt.Valid || got.LastError != "" || !got.LockedUntil.Valid || !got.LockedUntil.Time.Equal(takeover) || got.NextAttemptAt.Time.After(clk.now().Add(time.Second)) {
				t.Errorf("a worker without the lease wrote the row: %+v", got)
			}
		})
	}
}

// A slow batch cannot deliver a row twice. With a 2 minute lease, the first
// row takes 90 seconds, so the second starts at 90s, past nothing yet but 30s
// from the end of the batch's claim, and takes 60s: it ends after the claim's
// lease. The sweeper runs meanwhile. The row's own lease, extended just before
// its delivery, still holds, so the sweeper leaves it and no second worker
// delivers it.
func TestOutboxSlowBatchDoesNotDeliverTwice(t *testing.T) {
	t.Parallel()
	f := newOutboxFixture(t)
	ctx := context.Background()
	clk := &testClock{t: time.Now()}
	f.enqueue(t, clk.now())
	f.enqueue(t, clk.now())
	if _, err := f.pool.Exec(ctx, `UPDATE integration_outbox SET payload = jsonb_build_object('id', id) WHERE organization_id = $1`, f.org); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[int64]int{}
	sw := &outbox.Sweeper{Store: f.q, Now: clk.now}
	calls := 0
	slow := funcNotifier{fn: func(id int64) error {
		mu.Lock()
		seen[id]++
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			clk.advance(90 * time.Second)
		} else if n == 2 {
			clk.advance(60 * time.Second) // now past the claim's lease
			if err := sw.SweepOnce(ctx); err != nil {
				t.Error(err)
			}
		}
		return nil
	}}
	a := &outbox.Worker{Store: f.q, Targets: targetsOf(slow, nil), Now: clk.now, Lease: 2 * time.Minute}
	if _, err := a.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	b := &outbox.Worker{Store: f.q, Targets: targetsOf(slow, nil), Now: clk.now, Lease: 2 * time.Minute}
	if _, err := b.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 {
		t.Fatalf("delivered %d distinct rows, want 2", len(seen))
	}
	for id, c := range seen {
		if c != 1 {
			t.Errorf("row %d delivered %d times", id, c)
		}
	}
	for _, r := range f.rows(t) {
		if !r.DeliveredAt.Valid {
			t.Errorf("row %d not delivered", r.ID)
		}
	}
}
