package server

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// ConversationRestartPath restarts a session's harness (IMM-2641).
const ConversationRestartPath = ConversationPath + "/restart"

// Restart is POST .../conversations/{conversationID}/restart (IMM-2641): it
// ends the session's harness and leaves it idle with no harness, so the
// next message relaunches it on the same SDK session and reads the project's
// secrets, instructions, image resources and network rules as they are now,
// which a running harness never does (its environment is fixed at launch).
// It is Stop (same rights, same waiting, a turn in flight ends as a stop's
// does) followed by a reopen that records end_reason restart, the cause a
// relaunch reads to keep the permission mode (never inferred, as IMM-2635's
// rollout is). The launch is lazy, as a resume's is: a harness launched with
// nothing to send would sit running with no turn. Between the stop and the
// reopen the session reads stopped for a moment; a failure after the
// stop leaves it stopped, and Resume reopens it (the mode then resets).
// 409 for a single-reply session, one that has ended (stopped or
// failed), or one in flight on another server, as Stop answers.
func (a *SessionAPI) Restart(ctx context.Context, in *SessionInput) (*ConversationOutput, error) {
	defer a.wakeStream(in.SessionID)
	row, err := a.participantSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	if row.SingleReply {
		return nil, huma.Error409Conflict(errSingleReply.Error())
	}
	stopped, err := a.Stop(ctx, in)
	if err != nil {
		return nil, err
	}
	cur, err := a.q.GetSession(ctx, row.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchSession()
	}
	if err != nil {
		return nil, a.internal(ctx, "read session", err)
	}
	if cur.Status != SessionStopped {
		// Stop answered, then another request moved it (a resume): as it is.
		return stopped, nil
	}
	out, err := a.reopenStopped(ctx, cur, SessionEndRestart)
	if err != nil {
		return nil, err
	}
	a.log.Info("session restarted by the user",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)))
	return out, nil
}

// settingsChanged reports whether what the session's running harness
// launched with has changed since (IMM-2641): a project secret, the project's
// or organization's instructions, its network rules (IMM-2909), or the
// session's image (its pod resources) changed after the launch. r is the session's run here,
// never nil: only a harness running here can be out of date, and the caller
// asks only for one (a session with no run is not hinted; its next
// launch reads everything as it is). The launch time is the run's, not a stored
// one, and nothing is polled: one read of the changes' recorded times.
// A read that fails is false, logged: a missing hint costs nothing.
func (a *SessionAPI) settingsChanged(ctx context.Context, row sqlc.Session, r *sessionRun) bool {
	project, err := a.q.GetProject(ctx, row.ProjectID)
	if err != nil {
		a.log.Warn("session: read the project to compare its settings failed", zap.Error(err))
		return false
	}
	// Network rules count whether or not the live update reached the run
	// (IMM-2909): a restart is a fresh launch on the current rules. A change
	// that did not reach this run counts too, even when its audit row
	// predates the launch's clock reading (networkStale).
	r.mu.Lock()
	stale := r.networkStale
	r.mu.Unlock()
	at, err := a.q.ProjectSettingsChangedAt(ctx, sqlc.ProjectSettingsChangedAtParams{
		ProjectID: row.ProjectID, OrganizationID: project.OrganizationID, ImageID: row.ImageID,
	})
	if err != nil {
		a.log.Warn("session: read when its settings changed failed", zap.Error(err))
		return false
	}
	// A NULL (never recorded) is the zero time, which is never after a launch.
	// The two clocks differ: at is the database's audit-row time and
	// r.started is this process's clock at the launch, so a small skew can
	// flip a change made within moments of the launch either way. That is
	// acceptable because this only drives a hint: a missed or spurious
	// "Restart to apply" costs one tap, and nothing else reads it.
	return stale || at.Time.After(r.started)
}
