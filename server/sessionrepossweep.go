package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/settings"
	"github.com/andrewmyhre/huddle/volumes"
)

// The repository workspace sweep (IMM-3136). A session's /repos claim is made
// at its first launch and, until now, lived as long as the session row, so
// stopped, failed and abandoned sessions filled the agents namespace's storage
// quota and new sessions launched without /repos. Every reposSweepEvery the
// sweep deletes the claims that no pod mounts and whose session has been
// unused for longer than the retention (settings.SessionsReposRetentionKey,
// 24h by default); a stopped or failed session's claim goes after the much
// shorter settings.SessionsReposEndedGrace, since it ended for good. Idle,
// interrupted, queued, running and waiting sessions are held to the retention
// alone. "Unused" is the session row's updated_at, which every status change
// moves.
//
// A claim is never deleted when a pod mounts it, when the session has a run
// here or a harness listed live anywhere, when a resume holds its mark, or when
// it is already terminating. The session row stays: it is marked released
// (session_repos_released), the session view says so, and a resume makes a new
// claim and a fresh clone and clears the mark. Unpushed work in the claim is
// lost, which is why the default is a day.
//
// Each pass reads the cluster and the store, so any number of API replicas may
// run it: a claim another replica deleted first is success.

// reposSweepEvery is how often the sweep runs.
const reposSweepEvery = 5 * time.Minute

// reposSweepPassTimeout bounds one pass's work.
const reposSweepPassTimeout = 2 * time.Minute

// reposReleasedQueries is the store the sweep and the session view use for the
// released mark.
type reposReleasedQueries interface {
	MarkSessionReposReleased(ctx context.Context, id pgtype.UUID) error
	ClearSessionReposReleased(ctx context.Context, id pgtype.UUID) error
	GetSessionReposReleased(ctx context.Context, id pgtype.UUID) (pgtype.Timestamptz, error)
}

// WithReposRetention turns the repository workspace sweep on (IMM-3136,
// config's SessionsReposRetention): claims listed by l that nothing mounts are
// deleted, through WithRepoWorkspaces' remover, once their session has been
// unused for d. d of 0, or a nil l, keeps every claim until its session is
// deleted. Call it before Start.
func (a *SessionAPI) WithReposRetention(d time.Duration, l volumes.SessionRepoLister) *SessionAPI {
	a.reposRetention = max(d, 0)
	a.repoLister = l
	return a
}

// sweepRepoWorkspaces runs the sweep now and every reposSweepEvery until ctx
// ends.
func (a *SessionAPI) sweepRepoWorkspaces(ctx context.Context) {
	t := time.NewTicker(reposSweepEvery)
	defer t.Stop()
	for {
		a.sweepRepoWorkspacesOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// reposSweepResult is what one pass did.
type reposSweepResult struct {
	// released are the claims deleted, kept the ones left because a pod, a run
	// or a resume holds them or their session is not past its time yet, and
	// failed the deletes or reads that failed (the next pass tries again).
	released, kept, failed int
}

// sweepRepoWorkspacesOnce runs one pass and logs what it did.
func (a *SessionAPI) sweepRepoWorkspacesOnce(ctx context.Context) reposSweepResult {
	var res reposSweepResult
	if a.reposRetention <= 0 || a.repoLister == nil || a.repoWorkspaces == nil {
		return res
	}
	work, cancel := context.WithTimeout(ctx, reposSweepPassTimeout)
	defer cancel()
	claims, err := a.repoLister.ListSessionRepoClaims(work)
	if err != nil {
		if ctx.Err() == nil {
			a.log.Warn("sessions: list repository workspaces to release failed", zap.String("scope", logging.ScopeAPI), zap.Error(err))
		}
		return res
	}
	// The harnesses up, from the driver: a second look beside the pod listing.
	// A listing that fails releases nothing this pass.
	live, _, err := a.runner.liveHarnessSessions(work)
	if err != nil {
		if ctx.Err() == nil {
			a.log.Warn("sessions: list harnesses for the repository workspace sweep failed", zap.String("scope", logging.ScopeAPI), zap.Error(err))
		}
		return res
	}
	for _, c := range claims {
		if work.Err() != nil {
			break
		}
		if c.Mounted || c.Terminating || len(live[c.SessionID]) > 0 {
			res.kept++
			continue
		}
		switch a.sweepRepoClaim(work, c) {
		case reposReleased:
			res.released++
		case reposKept:
			res.kept++
		case reposFailed:
			res.failed++
		}
	}
	if res.released > 0 || res.failed > 0 {
		a.log.Info("sessions: repository workspaces released",
			zap.String("scope", logging.ScopeAPI), zap.Duration("retention", a.reposRetention),
			zap.Int("released", res.released), zap.Int("kept", res.kept), zap.Int("failed", res.failed))
	}
	return res
}

// reposOutcome is what the sweep did with one claim.
type reposOutcome int

const (
	reposKept reposOutcome = iota
	reposReleased
	reposFailed
)

// reposReleaseAfter is how long a session in status may go unused before its
// workspace is released: the grace for one that ended for good, the retention
// for every other.
func (a *SessionAPI) reposReleaseAfter(status string) time.Duration {
	if status == SessionStopped || status == SessionFailed {
		return min(settings.SessionsReposEndedGrace, a.reposRetention)
	}
	return a.reposRetention
}

// sweepRepoClaim deletes claim c when its session allows it. It holds the
// session's resume mark across the read and the delete, so no resume launches
// onto the claim between them; a mark held elsewhere keeps the claim.
func (a *SessionAPI) sweepRepoClaim(ctx context.Context, c volumes.SessionRepoClaim) reposOutcome {
	id, err := parseUUID(c.SessionID)
	if err != nil {
		return reposKept
	}
	done, ok := a.runner.beginResume(c.SessionID)
	if !ok {
		return reposKept
	}
	defer done()
	if a.runner.activeSession(c.SessionID) != nil {
		return reposKept
	}
	now := a.runner.now()
	rctx, cancel := context.WithTimeout(ctx, deleteStoreTimeout)
	defer cancel()
	row, err := a.q.GetSession(rctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// A claim whose session is gone (its delete's own removal failed): old
		// enough that no launch is making it, it is released with no row to mark.
		if now.Sub(c.Created) < a.reposRetention {
			return reposKept
		}
		return a.releaseRepoClaim(rctx, c, pgtype.UUID{})
	case err != nil:
		a.log.Warn("sessions: read a session to release its repository workspace failed", zap.String("scope", logging.ScopeAPI), zap.String("session_id", c.SessionID), zap.Error(err))
		return reposFailed
	case sessionInFlightStatus(row.Status), !row.UpdatedAt.Valid:
		return reposKept
	case now.Sub(row.UpdatedAt.Time) < a.reposReleaseAfter(row.Status):
		return reposKept
	}
	return a.releaseRepoClaim(rctx, c, row.ID)
}

// releaseRepoClaim deletes the claim and, for a session that still has a row,
// records that its workspace was released. A mark that fails to write is
// logged: the claim is gone either way, and a resume provisions a new one.
func (a *SessionAPI) releaseRepoClaim(ctx context.Context, c volumes.SessionRepoClaim, id pgtype.UUID) reposOutcome {
	if err := a.repoWorkspaces.RemoveSessionRepos(ctx, []string{c.SessionID}); err != nil {
		a.log.Warn("sessions: delete a repository workspace claim failed", zap.String("scope", logging.ScopeAPI), zap.String("claim", c.Name), zap.Error(err))
		return reposFailed
	}
	if id.Valid && a.reposQ != nil {
		if err := a.reposQ.MarkSessionReposReleased(ctx, id); err != nil {
			a.log.Warn("sessions: record a released repository workspace failed", zap.String("scope", logging.ScopeAPI), zap.String("session_id", c.SessionID), zap.Error(err))
		}
	}
	return reposReleased
}

// reposReleasedAt is when session id's repository workspace was released, or
// nil when it has not been (or the store is not there).
func (a *SessionAPI) reposReleasedAt(ctx context.Context, id pgtype.UUID) (*time.Time, error) {
	if a.reposQ == nil {
		return nil, nil
	}
	ts, err := a.reposQ.GetSessionReposReleased(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	case !ts.Valid:
		return nil, nil
	}
	t := ts.Time
	return &t, nil
}

// quotaFullText is the notice text of a launch whose repository workspace
// claim the namespace's storage quota refused (IMM-3136).
func (a *SessionAPI) quotaFullText() string {
	free := "ask an admin to free storage"
	if a.reposRetention > 0 {
		return fmt.Sprintf("The agents storage quota (harness, requests.storage) is full, so this session has no /repos: repositories could not be cloned. Ended sessions' workspaces are released after %s; %s or lower HUDDLE_SESSIONS_REPOS_RETENTION.", a.reposRetention, free)
	}
	return "The agents storage quota (harness, requests.storage) is full, so this session has no /repos: repositories could not be cloned. Workspaces of ended sessions are not released automatically (HUDDLE_SESSIONS_REPOS_RETENTION is 0); " + free + " or set a retention."
}
