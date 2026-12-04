// Package outbox delivers the integration outbox (IMM-2998, ADR 0004 section
// 6): a worker that claims due rows and hands each to the organization's
// Notifiers, and a sweeper that frees the rows of workers that died and
// deletes old rows.
//
// Delivery is at-least-once. A crash between a notifier's post and the
// delivered mark sends the row again, and a row with two targets is sent
// again to the one that succeeded when the other failed, so a notifier passes
// an idempotency key where its API offers one.
//
// A delivery that outlives its lease is at-least-once too: each row's lease is
// extended just before its delivery and DeliverTimeout is far below Lease, but
// a worker stalled past it (a paused process) can send a row another worker
// also takes. It then cannot mark or fail the row (both need the lease it
// holds), so the other worker's outcome stands. Notifiers see status changes
// that are not always news: UnclaimSession returning a session to idle after a
// failed resume emits session_finished, and the start-up interruption of
// running sessions emits session_failed for each; the payload's status,
// unattended and single_reply let a notifier filter. An INSERT with an initial
// idle or failed status enqueues nothing.
//
// Several replicas may run this at once (a rollout runs two pods for a
// while). Claim is one statement with FOR UPDATE SKIP LOCKED that also stamps
// a lease, so no row is held by two workers and no pod waits for another;
// the sweeper's statements are idempotent, so two sweepers are harmless.
package outbox

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/mail"
)

// The tunables. ADR 0004 section 6 and open question O3 set the retention and
// the attempt cap; neither number has a measurement behind it.
const (
	// DeliveredRetention is how long a delivered row is kept.
	DeliveredRetention = 7 * 24 * time.Hour
	// UndeliveredRetention is how long a row that was never delivered
	// (waiting, or dead-lettered) is kept, counted from its creation.
	UndeliveredRetention = 30 * 24 * time.Hour
	// MaxAttempts is how many times a row is claimed before it is given up.
	// A claim by a worker that then dies counts.
	MaxAttempts = 8
	// BaseBackoff is the wait after the first failure; it doubles per
	// failure up to MaxBackoff.
	BaseBackoff = time.Minute
	MaxBackoff  = time.Hour
	// DefaultLease is how long a claim holds a row before the sweeper may
	// free it. It must exceed DeliverTimeout.
	DefaultLease = 5 * time.Minute
	// DeliverTimeout bounds one row's delivery to all its targets.
	DeliverTimeout = time.Minute
	// DefaultPoll and DefaultSweep are how often the loops look.
	DefaultPoll  = 10 * time.Second
	DefaultSweep = time.Minute
	// DefaultBatch is how many rows one claim takes.
	DefaultBatch = 20
	// maxErrorText bounds the error text stored on a row.
	maxErrorText = 500
)

// Store is the outbox's storage. *sqlc.Queries satisfies it.
type Store interface {
	ClaimIntegrationOutbox(ctx context.Context, arg sqlc.ClaimIntegrationOutboxParams) ([]sqlc.IntegrationOutbox, error)
	ExtendIntegrationOutboxLease(ctx context.Context, arg sqlc.ExtendIntegrationOutboxLeaseParams) (int64, error)
	MarkIntegrationOutboxDelivered(ctx context.Context, arg sqlc.MarkIntegrationOutboxDeliveredParams) (int64, error)
	FailIntegrationOutbox(ctx context.Context, arg sqlc.FailIntegrationOutboxParams) (int64, error)
	DeadLetterExpiredIntegrationOutbox(ctx context.Context, arg sqlc.DeadLetterExpiredIntegrationOutboxParams) (int64, error)
	ReleaseExpiredIntegrationOutbox(ctx context.Context, arg sqlc.ReleaseExpiredIntegrationOutboxParams) (int64, error)
	DeleteExpiredIntegrationOutbox(ctx context.Context, arg sqlc.DeleteExpiredIntegrationOutboxParams) (int64, error)
}

// Target is one notifier to deliver a row to, with the host and the
// organization's configuration it needs.
type Target struct {
	Kind     string
	Notifier integrations.Notifier
	Host     integrations.Host
	Config   integrations.Config
}

// Targets says where an organization's rows go: its enabled integrations that
// are Notifiers.
type Targets interface {
	For(ctx context.Context, organizationID string) ([]Target, error)
}

// NoTargets has no target for any organization. It is what runs until an
// integration is registered (IMM-2989 stories after the framework): every row
// is then marked delivered at once. Keeping rows nobody can take would only
// grow the table until retention, and a notification replayed days later,
// when someone first enables an integration, would be noise.
type NoTargets struct{}

// For returns no targets.
func (NoTargets) For(context.Context, string) ([]Target, error) { return nil, nil }

// Backoff is the wait after a row's nth failed attempt (n is 1 for the
// first): one minute, doubling, capped at an hour.
func Backoff(n int32) time.Duration {
	d := BaseBackoff
	for i := int32(1); i < n; i++ {
		d *= 2
		if d >= MaxBackoff {
			return MaxBackoff
		}
	}
	return d
}

// ts is t at the microsecond precision Postgres stores, so a lease read back
// compares equal to the one sent.
func ts(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t.Truncate(time.Microsecond), Valid: true}
}

func uuidText(u pgtype.UUID) string {
	b := u.Bytes
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// Worker claims due rows and delivers them.
type Worker struct {
	Store   Store
	Targets Targets
	Log     *zap.Logger
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Lease, Batch and Poll override DefaultLease, DefaultBatch and
	// DefaultPoll when positive.
	Lease time.Duration
	Batch int32
	Poll  time.Duration
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w *Worker) log() *zap.Logger {
	if w.Log != nil {
		return w.Log
	}
	return zap.NewNop()
}

// RunOnce claims one batch and delivers it, returning how many rows it took.
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	lease, batch := w.Lease, w.Batch
	if lease <= 0 {
		lease = DefaultLease
	}
	if batch <= 0 {
		batch = DefaultBatch
	}
	now := w.now()
	rows, err := w.Store.ClaimIntegrationOutbox(ctx, sqlc.ClaimIntegrationOutboxParams{
		Now: ts(now), LeaseUntil: ts(now.Add(lease)), Batch: batch,
	})
	if err != nil {
		return 0, fmt.Errorf("claim the integration outbox: %w", err)
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			break // the lease runs out and the sweeper frees the rest
		}
		w.deliver(ctx, row, lease)
	}
	return len(rows), nil
}

// deliver sends one claimed row to every target of its organization. All must
// accept it for the row to be delivered; otherwise it is retried (to all
// targets, so one that already took it sees it again).
func (w *Worker) deliver(ctx context.Context, row sqlc.IntegrationOutbox, lease time.Duration) {
	// The batch shares one claim, so rows late in it may be near the end of
	// that lease. Give this row a full lease of its own first; if the lease
	// was already lost (swept and claimed elsewhere), leave the row alone.
	held := row.LockedUntil
	own := ts(w.now().Add(lease))
	if n, err := w.Store.ExtendIntegrationOutboxLease(ctx, sqlc.ExtendIntegrationOutboxLeaseParams{ID: row.ID, Held: held, Until: own}); err != nil || n == 0 {
		w.log().Warn("integration outbox: lease lost before delivery; the row is left to its new holder", zap.Int64("id", row.ID), zap.Error(err))
		return
	}
	dctx, cancel := context.WithTimeout(ctx, DeliverTimeout)
	defer cancel()
	err := w.send(dctx, row)
	// The mark must land even when ctx ended during the send.
	mctx, mcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer mcancel()
	now := w.now()
	if err == nil {
		if n, merr := w.Store.MarkIntegrationOutboxDelivered(mctx, sqlc.MarkIntegrationOutboxDeliveredParams{ID: row.ID, Now: ts(now), Lease: own}); merr != nil || n == 0 {
			w.log().Warn("integration outbox: mark delivered failed or lease lost; the row may be sent again", zap.Int64("id", row.ID), zap.Error(merr))
		}
		return
	}
	dead := row.Attempts >= MaxAttempts
	text := err.Error()
	if len(text) > maxErrorText {
		text = text[:maxErrorText]
	}
	if n, merr := w.Store.FailIntegrationOutbox(mctx, sqlc.FailIntegrationOutboxParams{
		ID: row.ID, LastError: text, Dead: dead, Now: ts(now), NextAttemptAt: ts(now.Add(Backoff(row.Attempts))), Lease: own,
	}); merr != nil || n == 0 {
		w.log().Warn("integration outbox: mark failed failed or lease lost; the sweeper frees the row if it is still ours", zap.Int64("id", row.ID), zap.Error(merr))
		return
	}
	w.log().Warn("integration outbox: delivery failed", zap.Int64("id", row.ID), zap.String("kind", row.Kind),
		zap.Int32("attempts", row.Attempts), zap.Bool("dead", dead), zap.String("error", text))
}

func (w *Worker) send(ctx context.Context, row sqlc.IntegrationOutbox) (err error) {
	targets, err := w.Targets.For(ctx, uuidText(row.OrganizationID))
	if err != nil {
		return fmt.Errorf("find the targets: %w", err)
	}
	n := integrations.Notification{Kind: row.Kind, Subject: subject(row.Kind), Body: row.Payload}
	var errs []error
	for _, t := range targets {
		if nerr := notify(ctx, t, n); nerr != nil {
			var secrets []string
			for _, s := range t.Config.Secrets {
				secrets = append(secrets, s)
			}
			errs = append(errs, fmt.Errorf("%s: %s", t.Kind, mail.Redact(nerr, secrets...)))
		}
	}
	return errors.Join(errs...)
}

// notify calls one notifier, turning a panic into an error so one bad
// integration cannot stop the worker.
func notify(ctx context.Context, t Target, n integrations.Notification) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("notifier panicked: %v", r)
		}
	}()
	return t.Notifier.Notify(ctx, t.Host, t.Config, n)
}

// subject is a fixed label for a kind. The session title is in the payload,
// not here: it is untrusted and a notifier decides how to show it.
func subject(kind string) string {
	switch kind {
	case "session_finished":
		return "Session finished"
	case "session_failed":
		return "Session failed"
	case "approval_needed":
		return "Approval needed"
	case "question_asked":
		return "Question asked"
	}
	return kind
}

// Run polls until ctx ends. With nothing due a poll is one indexed read.
func (w *Worker) Run(ctx context.Context) {
	poll := w.Poll
	if poll <= 0 {
		poll = DefaultPoll
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		// A full batch means more may be due: take them without waiting.
		for {
			n, err := w.RunOnce(ctx)
			if err != nil && ctx.Err() == nil {
				w.log().Warn("integration outbox: poll failed", zap.Error(err))
			}
			batch := w.Batch
			if batch <= 0 {
				batch = DefaultBatch
			}
			if err != nil || int32(n) < batch || ctx.Err() != nil {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Sweeper frees the rows of dead workers and deletes old rows.
type Sweeper struct {
	Store Store
	Log   *zap.Logger
	Now   func() time.Time
	Every time.Duration
}

func (s *Sweeper) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// SweepOnce does one pass: a lease that ran out on a row at its attempt cap
// is dead-lettered, one under the cap is freed for another try, and rows past
// retention are deleted. The order matters: dead-lettering first keeps the
// release from freeing a row that has no attempts left.
func (s *Sweeper) SweepOnce(ctx context.Context) error {
	now := ts(s.now())
	dead, err := s.Store.DeadLetterExpiredIntegrationOutbox(ctx, sqlc.DeadLetterExpiredIntegrationOutboxParams{Now: now, MaxAttempts: MaxAttempts})
	if err != nil {
		return fmt.Errorf("dead-letter expired leases: %w", err)
	}
	freed, err := s.Store.ReleaseExpiredIntegrationOutbox(ctx, sqlc.ReleaseExpiredIntegrationOutboxParams{Now: now, MaxAttempts: MaxAttempts})
	if err != nil {
		return fmt.Errorf("release expired leases: %w", err)
	}
	t := s.now()
	deleted, err := s.Store.DeleteExpiredIntegrationOutbox(ctx, sqlc.DeleteExpiredIntegrationOutboxParams{
		DeliveredBefore: ts(t.Add(-DeliveredRetention)), UndeliveredBefore: ts(t.Add(-UndeliveredRetention)),
	})
	if err != nil {
		return fmt.Errorf("delete old rows: %w", err)
	}
	if dead+freed+deleted > 0 && s.Log != nil {
		s.Log.Info("integration outbox: swept", zap.Int64("dead_lettered", dead), zap.Int64("freed", freed), zap.Int64("deleted", deleted))
	}
	return nil
}

// Run sweeps until ctx ends.
func (s *Sweeper) Run(ctx context.Context) {
	every := s.Every
	if every <= 0 {
		every = DefaultSweep
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := s.SweepOnce(ctx); err != nil && ctx.Err() == nil && s.Log != nil {
			s.Log.Warn("integration outbox: sweep failed", zap.Error(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Run runs the worker and the sweeper on q until ctx ends. There is no switch:
// idle, it is one indexed read every DefaultPoll and one cheap sweep every
// DefaultSweep, and with NoTargets it only marks rows delivered.
func Run(ctx context.Context, q Store, targets Targets, log *zap.Logger) {
	if targets == nil {
		targets = NoTargets{}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&Sweeper{Store: q, Log: log}).Run(ctx)
	}()
	(&Worker{Store: q, Targets: targets, Log: log}).Run(ctx)
	<-done
}
