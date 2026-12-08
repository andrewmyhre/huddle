package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The child sweep (IMM-3115). A dispatched sub-agent is a session of its own,
// and a busy parent dispatches dozens; once they have ended they only fill the
// parent's agent list. Every childSweepEvery the sweep deletes the sessions
// with a parent that have been stopped or failed for longer than the retention
// (settings.SessionsChildRetentionKey), each through the delete a person's
// Delete takes (deleteSession): its pods' harness check, its rows, its
// messages and events, its repository workspace and the sessions below it.
// Idle (waiting for a message), interrupted, queued and running children are
// never taken, nor is one with such a session below it, nor one whose result
// was not delivered to its parent (session_undelivered_results: its session is
// then the only copy of the reply), nor a top-level session. When a child
// ended is session_ends, which triggers on sessions keep (migration 000114).
//
// Each pass lists by age and deletes through the store's own fences, so any
// number of API replicas may run it at once: a row another replica deleted
// first reads as gone, and one that is in flight anywhere is refused.

// childSweepEvery is how often the child sweep runs.
const childSweepEvery = 5 * time.Minute

// childSweepBatch is how many expired children one batch lists, and
// childSweepMaxBatches the most batches one pass runs, so a pass after a long
// outage does not run unbounded.
const (
	childSweepBatch      = 50
	childSweepMaxBatches = 20
)

// childSweepPassTimeout bounds one pass's work, the deletes' store work
// included.
const childSweepPassTimeout = 2 * time.Minute

// WithChildRetention sets how long an ended sub-agent session is kept before
// the child sweep deletes it (IMM-3115, config's SessionsChildRetention). 0,
// the default, never deletes one. Call it before Start.
func (a *SessionAPI) WithChildRetention(d time.Duration) *SessionAPI {
	a.childRetention = max(d, 0)
	return a
}

// sweepEndedChildren runs the child sweep now and every childSweepEvery until
// ctx ends.
func (a *SessionAPI) sweepEndedChildren(ctx context.Context) {
	t := time.NewTicker(childSweepEvery)
	defer t.Stop()
	for {
		a.sweepEndedChildrenOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// childSweepResult is what one pass did.
type childSweepResult struct {
	// deleted are the children deleted, subSessions the sessions below them
	// that went with them.
	deleted, subSessions int
	// held are the children left because a session below one has not ended.
	held int
	// skipped are the children a delete refused: a harness still up, a run
	// here, busy, or a store error. The next pass tries them again.
	skipped int
}

// sweepEndedChildrenOnce runs one pass of the child sweep and logs what it did.
func (a *SessionAPI) sweepEndedChildrenOnce(ctx context.Context) childSweepResult {
	var res childSweepResult
	if a.childRetention <= 0 {
		return res
	}
	work, cancel := context.WithTimeout(ctx, childSweepPassTimeout)
	defer cancel()
	// The page key: each batch lists the expired children after the last one
	// the pass saw, so a batch of children it could not delete (held by an
	// unended session below, or refused) does not stop it reaching the later
	// ones. A child deleted or left behind the key is the next pass's again.
	after := sqlc.ListExpiredChildSessionsParams{
		RetentionSeconds: a.childRetention.Seconds(), RowLimit: childSweepBatch,
		AfterEndedAt: pgtype.Timestamptz{InfinityModifier: pgtype.NegativeInfinity, Valid: true},
		AfterID:      pgtype.UUID{Valid: true},
	}
	for range childSweepMaxBatches {
		rows, err := a.q.ListExpiredChildSessions(work, after)
		if err != nil {
			if ctx.Err() == nil {
				a.log.Warn("sessions: list ended sub-agent sessions to delete failed", zap.String("scope", logging.ScopeAPI), zap.Error(err))
			}
			break
		}
		if len(rows) == 0 {
			break
		}
		last := rows[len(rows)-1]
		after.AfterEndedAt, after.AfterID = last.EndedAt, last.ID
		// One listing of the driver's harnesses per batch, as a bulk delete
		// takes; a listing that fails deletes nothing this pass.
		bulk := &bulkDelete{spareRuns: true}
		live, ok, err := a.runner.liveHarnessSessions(work)
		if err != nil {
			if ctx.Err() == nil {
				a.log.Warn("sessions: list harnesses for the sub-agent sweep failed", zap.String("scope", logging.ScopeAPI), zap.Error(err))
			}
			break
		}
		if ok {
			bulk.live = live
		}
		for _, row := range rows {
			switch a.sweepChild(work, row.ID, bulk) {
			case childDeleted:
				res.deleted++
			case childHeld:
				res.held++
			case childSkipped:
				res.skipped++
			}
		}
		res.subSessions += bulk.subSessions
		if len(rows) < childSweepBatch || work.Err() != nil {
			break
		}
	}
	if res.deleted > 0 || res.skipped > 0 {
		a.log.Info("sessions: ended sub-agent sessions deleted",
			zap.String("scope", logging.ScopeAPI),
			zap.Duration("retention", a.childRetention),
			zap.Int("deleted", res.deleted), zap.Int("sub_sessions", res.subSessions),
			zap.Int("held", res.held), zap.Int("skipped", res.skipped))
	}
	return res
}

// childOutcome is what the sweep did with one child.
type childOutcome int

const (
	childGone childOutcome = iota
	childDeleted
	childHeld
	childSkipped
)

// sweepChild deletes the ended child id unless a session below it has not
// ended, or it is no longer an ended child.
func (a *SessionAPI) sweepChild(ctx context.Context, id pgtype.UUID, bulk *bulkDelete) childOutcome {
	sid := uuidString(id)
	rctx, cancel := context.WithTimeout(ctx, deleteStoreTimeout)
	row, err := a.q.GetSession(rctx, id)
	if err == nil {
		var unended int64
		if unended, err = a.q.CountUnendedSessionDescendants(rctx, id); err == nil && unended > 0 {
			cancel()
			return childHeld
		}
	}
	cancel()
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return childGone
	case err != nil:
		a.log.Warn("sessions: read a sub-agent session to delete failed", zap.String("scope", logging.ScopeAPI), zap.String("session_id", sid), zap.Error(err))
		return childSkipped
	case !row.ParentSessionID.Valid || !childEnded(row.Status):
		// Changed since the listing (or never a child): not this sweep's.
		return childGone
	}
	err = a.deleteSession(ctx, row, bulk, &bulk.subSessions)
	var se huma.StatusError
	switch {
	case err == nil:
		return childDeleted
	case errors.As(err, &se) && se.GetStatus() == http.StatusNotFound:
		return childGone
	default:
		a.log.Debug("sessions: an ended sub-agent session was left for the next sweep", zap.String("scope", logging.ScopeAPI), zap.String("session_id", sid), zap.Error(err))
		return childSkipped
	}
}

// childEnded reports whether a child in status has ended, for the sweep:
// stopped or failed. Idle waits for a message, interrupted can be resumed.
func childEnded(status string) bool {
	return status == SessionStopped || status == SessionFailed
}

// markResultUndelivered records that the child childID's result was not
// delivered to its parent (session_undelivered_results), so the child sweep
// never deletes its session, the only copy of the reply. A write that fails is
// logged at warn: the child is then collected after the retention as usual.
func (a *SessionAPI) markResultUndelivered(ctx context.Context, childID string) {
	id, err := parseUUID(childID)
	if err == nil {
		err = a.q.MarkSessionResultUndelivered(ctx, id)
	}
	if err != nil {
		a.log.Warn("sessions: record an undelivered sub-agent result failed", zap.String("scope", logging.ScopeAPI), zap.String("session_id", childID), zap.Error(err))
	}
}
