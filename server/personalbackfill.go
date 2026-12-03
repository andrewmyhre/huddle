package server

import (
	"context"
	"errors"
	"fmt"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/settings"
)

// The personal-organization backfill (IMM-2740, plan item 3h of
// docs/personal-organization.md): a one-shot startup job that gives every
// existing user the personal organization and General project a new user gets
// from the ensure route, by calling the same EnsurePersonalOrganization.

// PersonalBackfillJobs is what the backfill reads and writes around the
// ensure calls (db.Backfills).
type PersonalBackfillJobs interface {
	// Done reports whether the named backfill has a completion record.
	Done(ctx context.Context, name string) (bool, error)
	// Complete writes the completion record.
	Complete(ctx context.Context, name string) error
	// UnblockedSubjects lists the users who are not blocked.
	UnblockedSubjects(ctx context.Context) ([]string, error)
	// WithLock runs fn under the backfill advisory lock and reports whether
	// it ran (false: another pod holds the lock).
	WithLock(ctx context.Context, fn func(context.Context) error) (bool, error)
}

// BackfillResult counts what a personal-organization backfill did. It names
// no user: the counts are all that is logged.
type BackfillResult struct {
	// Skipped is true when the run did nothing: the completion record
	// exists, or another pod holds the lock.
	Skipped bool
	// Reason says why Skipped is set: "already done" or "another pod is running it".
	Reason string
	// Created, Restored and Existing count users whose ensure made an
	// organization, put back a stripped Owner binding, or found both in place.
	Created, Restored, Existing int
	// SkippedInviteOnly counts users left out because the install is
	// invite-only and they hold no binding outside a personal organization.
	SkippedInviteOnly int
	// Failed counts users whose ensure or binding read failed. Any failure
	// means no completion record, so the next startup runs again.
	Failed int
}

// ErrBackfillIncomplete is returned when some users could not be covered, so
// no completion record was written.
var ErrBackfillIncomplete = errors.New("personal organization backfill did not cover every user")

// BackfillPersonalOrganizations ensures a personal organization for every
// unblocked user, once per environment. It takes the backfill advisory lock
// (one pod runs it), does nothing when the completion record exists, and
// writes the record only when every user was covered, so a failed run reruns
// and a finished one never recreates an organization an Admin deleted.
//
// Each user is its own ensure transaction under the binding lock, so the
// whole run is safe to repeat: a user who has an organization is a no-op.
// In any mode but open, a user with no binding granted outside a personal
// organization is skipped, as the ensure route refuses them (they could not
// sign in again). A user who first signs in after the run is created by the
// ensure route as any new user.
func (o *OrganizationAPI) BackfillPersonalOrganizations(ctx context.Context, jobs PersonalBackfillJobs) (BackfillResult, error) {
	var res BackfillResult
	if o.personalStore == nil {
		return res, errors.New("personal organizations are not available")
	}
	ran, err := jobs.WithLock(ctx, func(ctx context.Context) error {
		done, err := jobs.Done(ctx, db.PersonalOrganizationBackfill)
		if err != nil {
			return err
		}
		if done {
			res.Skipped, res.Reason = true, "already done"
			return nil
		}
		subjects, err := jobs.UnblockedSubjects(ctx)
		if err != nil {
			return err
		}
		for _, sub := range subjects {
			o.backfillOne(ctx, sub, &res)
		}
		if res.Failed > 0 {
			return fmt.Errorf("%w: %d of %d users failed", ErrBackfillIncomplete, res.Failed, len(subjects))
		}
		return jobs.Complete(ctx, db.PersonalOrganizationBackfill)
	})
	if err == nil && !ran {
		res.Skipped, res.Reason = true, "another pod is running it"
	}
	o.log.Info("personal organization backfill",
		zap.Bool("skipped", res.Skipped), zap.String("reason", res.Reason),
		zap.Int("created", res.Created), zap.Int("restored", res.Restored), zap.Int("existing", res.Existing),
		zap.Int("skipped_invite_only", res.SkippedInviteOnly), zap.Int("failed", res.Failed), zap.Error(err))
	return res, err
}

// backfillOne ensures one user's personal organization and tallies it.
func (o *OrganizationAPI) backfillOne(ctx context.Context, sub string, res *BackfillResult) {
	if o.signup != settings.SignupOpen {
		bound, err := o.bindings.HasBinding(sub)
		if err != nil {
			o.log.Warn("backfill: read a user's bindings failed", zap.Error(err))
			res.Failed++
			return
		}
		if !bound {
			res.SkippedInviteOnly++
			return
		}
	}
	var ensured db.EnsuredPersonalOrganization
	err := o.bindings.Atomically(func() error {
		var err error
		ensured, err = o.personalStore.EnsurePersonalOrganization(ctx, sub, o.generalProvisioner(ctx))
		if err != nil {
			return err
		}
		return o.reloadAfterEnsure(ctx, sub, ensured)
	})
	switch {
	case err != nil:
		o.log.Warn("backfill: ensure a personal organization failed", zap.Error(err))
		res.Failed++
	case ensured.Created:
		res.Created++
	case ensured.BindingRestored:
		res.Restored++
	default:
		res.Existing++
	}
}
