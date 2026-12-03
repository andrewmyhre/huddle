package main

import (
	"context"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/server"
)

// backfillTimeout bounds the personal-organization backfill, which makes a
// volume claim per user.
const backfillTimeout = 10 * time.Minute

// personalBackfiller is server.OrganizationAPI's backfill, for a fake in tests.
type personalBackfiller interface {
	BackfillPersonalOrganizations(ctx context.Context, jobs server.PersonalBackfillJobs) (server.BackfillResult, error)
}

// personalBackfill is the one-shot personal-organization backfill (IMM-2740)
// and the setting that gates it.
type personalBackfill struct {
	// enabled is HUDDLE_PERSONAL_ORG_BACKFILL. Off, nothing runs.
	enabled bool
	runner  personalBackfiller
	jobs    server.PersonalBackfillJobs
	log     *zap.Logger
}

// start runs the backfill in the background when enabled, and returns what
// waits for it to stop (it stops with ctx). It is called from runBackground,
// which core runs beside the listener, so a run that makes a volume claim per
// user never delays /health: a run before listening would hold the pod past
// the liveness probe, crashloop it and leave claims behind. The advisory lock
// still makes one pod run it. A failure is logged and does not stop the
// server: the run leaves no completion record, so the next start runs again.
// A nil receiver does nothing.
func (b *personalBackfill) start(ctx context.Context) (wait func()) {
	if b == nil || !b.enabled {
		return func() {}
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(ctx, backfillTimeout)
		defer cancel()
		if _, err := b.runner.BackfillPersonalOrganizations(ctx, b.jobs); err != nil {
			b.log.Error("personal organization backfill failed; it runs again at the next start", zap.Error(err))
		}
	}()
	return wg.Wait
}
