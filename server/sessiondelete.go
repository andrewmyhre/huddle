package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/volumes"
)

// Deleting sessions (IMM-2449). A session is deleted for good:
// its row, and with it (ON DELETE CASCADE, in the same statement) its
// messages, events and attachment records. Files staged in the project's
// folder belong to the project and are left alone. A session in flight
// here is stopped first, the way Stop stops it; one in flight on another
// server is refused with 409, never deleted under that server's run.

// maxBulkDelete is the most sessions one bulk delete deletes. Their
// runs here are all asked to stop at once, so the call waits about as long
// as one stop, not one per session.
const maxBulkDelete = 100

// bulkDeleteWait bounds how long a bulk delete waits for its runs here to
// stop, from when it asked them. It is detached from the request: a client
// that goes away does not leave sessions stopped but not deleted.
const bulkDeleteWait = 30 * time.Second

// deleteStoreTimeout bounds the store work of one delete once it has
// decided to delete (the pre-read, the delete and its re-read). It is
// detached from the request, so a run stopped for the delete is deleted
// even if the request ends just after the stop.
const deleteStoreTimeout = 10 * time.Second

// errDeleteStopping: the request ended before the session's run here
// had stopped, so nothing was deleted.
var errDeleteStopping = errors.New("the conversation is still stopping; try again")

// errDeleteHarnessLive: no run of the session is here, but a harness
// launched for it is still up, on another server (an idle session
// there keeps its harness) or still shutting down.
var errDeleteHarnessLive = errors.New("a harness of the conversation is still running, on another server or shutting down; try again shortly")

// Delete is DELETE .../conversations/{conversationID}: it stops the
// session's run when it is in flight here and deletes the
// session with everything stored for it. 204; 404 for an unknown id or
// one of another project; 409 while it is in flight on another server.
// Deleting a session also deletes every session below it, to any depth, with
// their messages and events (IMM-2652); the Huddle-Deleted-Sub-Sessions
// header says how many.
func (a *SessionAPI) Delete(ctx context.Context, in *SessionInput) (*DeleteSessionOutput, error) {
	row, err := a.session(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	bulk := &bulkDelete{}
	if err := a.deleteSession(ctx, row, nil, &bulk.subSessions); err != nil {
		return nil, err
	}
	return &DeleteSessionOutput{DeletedSubSessions: bulk.subSessions}, nil
}

// DeleteSessionOutput is the response of a single delete: 204, with the
// number of sub-sessions the delete removed with it.
type DeleteSessionOutput struct {
	DeletedSubSessions int `header:"Huddle-Deleted-Sub-Sessions" doc:"How many sessions below the deleted one were deleted with it (IMM-2652), to any depth: the sub-sessions it started, and theirs. 0 for a session with none."`
}

// bulkDelete is what one bulk delete shares across its rows.
type bulkDelete struct {
	// live is the driver's live harnesses by session, listed once for
	// the whole call; nil when the launcher cannot list them all at once,
	// and each row is then asked about alone.
	live map[string][]string
	// ranHere are the rows whose run was here when the call asked the runs
	// to stop. Their harness is in live (it was listed first), and like a
	// run a single delete has just stopped they are not checked against it.
	ranHere map[string]bool
	// subSessions counts the sub-sessions the call's deletes removed
	// (IMM-2652).
	subSessions int
	// spareRuns refuses (409) a row whose run is here rather than stopping
	// it: the child sweep (IMM-3115) deletes only what has already ended, and
	// a run here means it has not.
	spareRuns bool
}

// deleteSession stops row's run here, if it has one, and deletes row.
// It holds the session's resume mark throughout, so no resume can
// launch a new run here between the stop and the delete: a message that
// arrives meanwhile waits for the mark, then reads the session again
// and finds it gone (404). A resume on another server cannot slip in
// either: the delete applies only while the stored status is not running
// or queued, so whichever of the claim and the delete commits second finds
// nothing to do.
//
// A single delete (bulk nil) runs its store work detached from ctx, so a
// stop that happened is followed by its delete. A bulk delete passes its
// own detached, budgeted ctx, and the store work stays inside that budget.
func (a *SessionAPI) deleteSession(ctx context.Context, row sqlc.Session, bulk *bulkDelete, subs *int) error {
	id := uuidString(row.ID)
	done, err := a.holdResumeMark(ctx, id)
	if err != nil {
		return err
	}
	defer done()
	// Refused before anything is stopped: the sessions below go with it.
	if err := a.refuseRunningDescendant(ctx, row.ID); err != nil {
		return err
	}
	// The store work, and the harness listing, once the delete is decided.
	storeParent := context.WithoutCancel(ctx)
	if bulk != nil {
		storeParent = ctx
	}
	sctx, cancel := context.WithTimeout(storeParent, deleteStoreTimeout)
	defer cancel()
	if r := a.runner.activeSession(id); r != nil && bulk != nil && bulk.spareRuns {
		return huma.Error409Conflict(errSessionBusy.Error())
	} else if r != nil {
		// A run already ending for another reason keeps that ending; it is
		// waited for all the same. Its slot, granted or waited for, goes
		// back as the run ends (sessionRun.drive), so the next turn in
		// its provider's line proceeds.
		r.requestStop()
		select {
		case <-r.finished:
		case <-ctx.Done():
			return huma.Error503ServiceUnavailable(errDeleteStopping.Error())
		}
	} else if bulk == nil || !bulk.ranHere[id] {
		// No run here: one whose harness is still up elsewhere (an idle
		// session on another server keeps its harness and is stored
		// idle) must not be deleted under it. The same listing guards a
		// resume (IMM-2129). A run that was here and has just stopped is
		// not asked: its own harness may still be shutting down. The check
		// is best effort against a harness launching at this moment: a
		// resume elsewhere claims the row (running) before it launches, and
		// the delete's status fence then refuses it, but a harness the
		// listing missed for any other reason is not seen.
		live, err := a.liveFor(sctx, id, bulk)
		switch {
		case err != nil:
			a.log.Warn("session: list its harnesses failed", zap.Error(err))
			return huma.Error503ServiceUnavailable("could not check for a harness still running for the conversation; try again")
		case len(live) > 0:
			a.log.Warn("session: delete refused; a harness of the session is still running",
				zap.String("scope", logging.ScopeAPI),
				zap.String("request_id", RequestIDFromContext(ctx)),
				zap.String("session_id", id),
				zap.Strings("harnesses", live))
			return huma.Error409Conflict(errDeleteHarnessLive.Error())
		}
	}
	if a.beforeDelete != nil {
		a.beforeDelete(id)
	}
	// One wake-up for the project covers the sessions below this one that go with it (IMM-2652): they share it.
	defer a.listingChanged(row.ProjectID)
	// The sessions below it go with it by the foreign key (IMM-2652): counted
	// first, to any depth, so the answer can say how many.
	descendants, err := a.q.CountSessionDescendants(sctx, row.ID)
	if err != nil {
		return a.internal(ctx, "count sub-sessions", err)
	}
	// Their repository workspaces go with them (IMM-3041): named now, because
	// the rows that name them are gone after the delete.
	var below []pgtype.UUID
	if a.repoWorkspaces != nil && descendants > 0 {
		if below, err = a.q.ListSessionDescendantIDs(sctx, row.ID); err != nil {
			return a.internal(ctx, "list sub-sessions", err)
		}
	}
	n, err := a.q.DeleteSession(sctx, sqlc.DeleteSessionParams{ID: row.ID, ProjectID: row.ProjectID})
	if err != nil {
		return a.internal(ctx, "delete session", err)
	}
	if n == 0 {
		cur, err := a.q.GetSession(sctx, row.ID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			// Deleted by another request first.
			return errNoSuchSession()
		case err != nil:
			return a.internal(ctx, "read session", err)
		case sessionInFlightStatus(cur.Status):
			// In flight on another server. A row left running or queued
			// by a run whose final status write failed reads the same, and
			// nothing clears it until a server starts: its Sweep
			// (MarkRunningSessionsInterrupted) marks it interrupted,
			// and it deletes after that.
			return huma.Error409Conflict(errRunningElsewhere.Error())
		default:
			// The delete's own guard may have refused: a sub-agent resumed
			// since the early read (IMM-3101).
			if err := a.refuseRunningDescendant(ctx, row.ID); err != nil {
				return err
			}
			return a.internal(ctx, "delete session", fmt.Errorf("no row deleted with status %s", cur.Status))
		}
	}
	if subs != nil {
		*subs += int(descendants)
	}
	a.removeRepoWorkspaces(ctx, append([]pgtype.UUID{row.ID}, below...))
	// An event stream still open reads no row on its next pass and ends
	// (streamLive).
	a.runner.forgetNoHello(id)
	by, _ := actorFromContext(ctx)
	a.log.Info("session deleted",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", id),
		zap.String("project", uuidString(row.ProjectID)),
		zap.String("status", row.Status),
		zap.String("by", by))
	return nil
}

// refuseRunningDescendant is a 409 naming a sub-agent below session id that
// is running or queued (IMM-3101), nil when none is. Deleting id deletes the
// sessions below it by the foreign key's cascade, which a person who resumed a
// finished sub-agent would see as their live conversation vanishing. The store
// is asked, so a run on another server counts.
func (a *SessionAPI) refuseRunningDescendant(ctx context.Context, id pgtype.UUID) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteStoreTimeout)
	defer cancel()
	titles, err := a.q.ListRunningSessionDescendantTitles(sctx, id)
	if err != nil {
		return a.internal(ctx, "list running sub-sessions", err)
	}
	if len(titles) == 0 {
		return nil
	}
	return huma.Error409Conflict(fmt.Sprintf("the conversation has a sub-agent still running (%s); stop it or wait for it to finish, then delete", titles[0]))
}

// liveFor names session id's live harnesses: from the bulk call's one
// listing when it has one, else by asking the driver about id alone.
func (a *SessionAPI) liveFor(ctx context.Context, id string, bulk *bulkDelete) ([]string, error) {
	if bulk != nil && bulk.live != nil {
		return bulk.live[id], nil
	}
	return a.runner.liveHarnesses(ctx, id)
}

// holdResumeMark takes session id's resume mark (beginResume). A resume
// in progress here is waited for, a few rounds, and its run is then stopped
// by the caller like any other.
func (a *SessionAPI) holdResumeMark(ctx context.Context, id string) (func(), error) {
	for range sessionSendRounds {
		if done, ok := a.runner.beginResume(id); ok {
			return done, nil
		}
		ch := a.runner.resumingC(id)
		if ch == nil {
			continue
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, huma.Error503ServiceUnavailable("the conversation is still starting; try again")
		}
	}
	return nil, huma.Error409Conflict(errSessionBusy.Error())
}

// DeleteSessionsInput names the sessions of a project a bulk
// delete removes, by status.
type DeleteSessionsInput struct {
	ProjectID string   `path:"projectID" doc:"The project's id or its slug."`
	Status    []string `query:"status" required:"true" enum:"running,queued,idle,stopped,failed,interrupted" doc:"The statuses to delete, comma separated, at least one: queued clears the project's queue of conversations waiting for a provider slot."`
	Limit     int      `query:"limit" minimum:"1" maximum:"100" doc:"The most to delete, oldest first (1 to 100). Required unless dry_run: send the number the confirmation named, so a mistyped dry_run cannot delete more than was confirmed, and conversations that match after the confirmation are not deleted too. A dry run without it counts against 100."`
	DryRun    bool     `query:"dry_run" doc:"Delete nothing; answer matched (and has_more) only, for a confirmation that names what the delete would do."`
}

// DeleteConversationsOutput is the response of a bulk delete.
type DeleteConversationsOutput struct {
	Body struct {
		Matched            int      `json:"matched" doc:"How many of the project's conversations were in the statuses named when the call listed them. The call deletes the oldest min(matched, limit)."`
		Deleted            int      `json:"deleted" doc:"How many conversations were deleted (0 for a dry run)."`
		Skipped            int      `json:"skipped" doc:"How many listed were left in place: in flight on another server, a harness still up elsewhere, busy or still starting, or still stopping when the call's 30-second budget ran out. Try again shortly."`
		StoppedIDs         []string `json:"stopped_ids" doc:"The skipped conversations this call stopped but could not delete: they are now stopped (or about to be), so a retry by the same status will not list them. Delete each by id."`
		DeletedSubSessions int      `json:"deleted_sub_sessions" doc:"How many sessions below the deleted ones were deleted with them (IMM-2652), to any depth, on top of deleted."`
		HasMore            bool     `json:"has_more" doc:"More conversations matched than limit; call again for the rest."`
	}
}

// DeleteMany is DELETE /api/v1/projects/{projectID}/conversations: it deletes
// the oldest limit (at most maxBulkDelete) of the project's sessions in
// the statuses named, each as Delete does, and answers how many. The runs
// here among them are asked to stop together first, and are waited for up
// to bulkDeleteWait, detached from the request.
func (a *SessionAPI) DeleteMany(ctx context.Context, in *DeleteSessionsInput) (*DeleteConversationsOutput, error) {
	project, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	statuses := in.Status
	if !in.DryRun && in.Limit == 0 {
		// A real delete names its number: a dropped or misspelled dry_run
		// must not turn a count into a delete of 100.
		return nil, huma.Error422UnprocessableEntity("limit is required for a delete (1 to 100): send the number the confirmation named, or dry_run=true to count",
			&huma.ErrorDetail{Location: "query.limit", Message: "required unless dry_run is true"})
	}
	limit := maxBulkDelete
	if in.Limit > 0 {
		limit = min(in.Limit, maxBulkDelete)
	}
	out := &DeleteConversationsOutput{}
	out.Body.StoppedIDs = []string{}
	matched, err := a.q.CountProjectSessionsByStatus(ctx, sqlc.CountProjectSessionsByStatusParams{ProjectID: project.ID, Statuses: statuses})
	if err != nil {
		return nil, a.internal(ctx, "count sessions to delete", err)
	}
	out.Body.Matched = int(matched)
	out.Body.HasMore = out.Body.Matched > limit
	if in.DryRun {
		return out, nil
	}
	ids, err := a.q.ListProjectSessionIDsByStatus(ctx, sqlc.ListProjectSessionIDsByStatusParams{
		ProjectID: project.ID, Statuses: statuses, RowLimit: int32(limit),
	})
	if err != nil {
		return nil, a.internal(ctx, "list sessions to delete", err)
	}
	// The driver's live harnesses, once for the whole call and before
	// anything is stopped or deleted: one listing rather than one per row,
	// and a listing that fails refuses the call while nothing has changed.
	bulk := &bulkDelete{}
	if len(ids) > 0 {
		live, ok, err := a.runner.liveHarnessSessions(ctx)
		if err != nil {
			a.log.Warn("session: list harnesses for a bulk delete failed", zap.Error(err))
			return nil, huma.Error503ServiceUnavailable("could not list the running harnesses to check the conversations against; nothing was deleted or stopped; try again")
		}
		if ok {
			bulk.live = live
		}
	}
	if a.afterDeleteList != nil {
		a.afterDeleteList()
	}
	budget := a.bulkDeleteBudget
	if budget <= 0 {
		budget = bulkDeleteWait
	}
	// Detached: once runs are asked to stop, a client going away must not
	// strand them stopped and undeleted. The budget bounds the whole call:
	// the waits and each row's store work (deleteSession derives its
	// store context from work), so past it the rest are skipped at once.
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), budget)
	defer cancel()
	asked := map[string]bool{}
	bulk.ranHere = asked
	for _, id := range ids {
		sid := uuidString(id)
		if a.refuseRunningDescendant(work, id) != nil {
			// Not stopped: its delete is refused below, with the reason.
			continue
		}
		if r := a.runner.activeSession(sid); r != nil {
			r.requestStop()
			asked[sid] = true
		}
	}
	for _, id := range ids {
		ok, err := a.deleteListed(work, id, bulk)
		switch {
		case ok:
			out.Body.Deleted++
			out.Body.DeletedSubSessions = bulk.subSessions
		case err == nil:
			// Gone already.
		default:
			out.Body.Skipped++
			if asked[uuidString(id)] {
				out.Body.StoppedIDs = append(out.Body.StoppedIDs, uuidString(id))
			}
		}
	}
	a.log.Info("sessions deleted in bulk",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project.ID)),
		zap.Strings("statuses", statuses),
		zap.Int("matched", out.Body.Matched), zap.Int("deleted", out.Body.Deleted), zap.Int("skipped", out.Body.Skipped),
		zap.Strings("stopped_ids", out.Body.StoppedIDs), zap.Bool("has_more", out.Body.HasMore))
	return out, nil
}

// deleteListed deletes session id, found by the project's listing. It
// reports false with no error for one that is gone, and an error for one
// left in place.
func (a *SessionAPI) deleteListed(ctx context.Context, id pgtype.UUID, bulk *bulkDelete) (bool, error) {
	rctx, cancel := context.WithTimeout(ctx, deleteStoreTimeout)
	row, err := a.q.GetSession(rctx, id)
	cancel()
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, a.internal(ctx, "read session", err)
	}
	err = a.deleteSession(ctx, row, bulk, &bulk.subSessions)
	var se huma.StatusError
	if errors.As(err, &se) && se.GetStatus() == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}

// WithRepoWorkspaces has a session's delete remove its repository workspace
// claim, and those of the sessions that go with it (IMM-3041); nil removes
// none (the local runtime has no claims).
func (a *SessionAPI) WithRepoWorkspaces(p volumes.SessionRepoRemover) *SessionAPI {
	a.repoWorkspaces = p
	return a
}

// removeRepoWorkspaces deletes the repository workspace claim of each session
// in ids after their rows are deleted. A failure is logged, with the claim
// names to delete by hand, and does not fail the delete: the session is gone
// and cannot be retried, and a claim that outlives it holds only a clone.
func (a *SessionAPI) removeRepoWorkspaces(ctx context.Context, ids []pgtype.UUID) {
	if a.repoWorkspaces == nil {
		return
	}
	strs := make([]string, 0, len(ids))
	claims := make([]string, 0, len(ids))
	for _, id := range ids {
		strs = append(strs, uuidString(id))
		claims = append(claims, volumes.SessionReposClaim(uuidString(id)))
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteStoreTimeout)
	defer cancel()
	if err := a.repoWorkspaces.RemoveSessionRepos(rctx, strs); err != nil {
		a.log.Warn("session: delete the repository workspace claims failed; delete them by hand",
			zap.String("request_id", RequestIDFromContext(ctx)), zap.Strings("claims", claims), zap.Error(err))
	}
}
