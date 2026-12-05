package server

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Starting an idle agent on a goal (IMM-3072). A goal a person sets or
// approves while the agent is waiting for input would otherwise sit unread
// until the person typed something, so the server sends the agent a prompt on
// the person's behalf: the same message a person's follow-up is, through
// sendMessage, so the resume of an interrupted session, queueing, the
// subscription check, the stream record and idempotency all behave as for a
// typed message.

// NoticeGoalKickFailed is the notice stored when the prompt that starts the
// agent on a newly set goal could not be sent. The goal itself is saved.
const NoticeGoalKickFailed = "goal_kick_failed"

// goalKickTimeout bounds a kick: a resume launches a harness and waits for its
// Hello.
const goalKickTimeout = 2 * time.Minute

// goalKickPrompt is the prompt that starts the agent on g.
// With report false the harness has no goal_report tool (IMM-3075), so the
// prompt leaves the sentence about it out: the goal is saved and shown anyway.
func goalKickPrompt(g *SessionGoal, report bool) string {
	var b strings.Builder
	b.WriteString("The goal was set: " + g.Objective + ".")
	if g.Criteria != "" {
		b.WriteString("\nCriteria:\n" + g.Criteria + "\n")
	} else {
		b.WriteString(" ")
	}
	if report {
		b.WriteString("Work toward it now; check the criteria and report with the mcp__huddle_goal__goal_report tool when it is met or blocked.")
	} else {
		b.WriteString("Work toward it now and check the criteria.")
	}
	return b.String()
}

// goalKickable says whether the agent of row, as it is now, is idle: waiting
// for its next message (idle) or ended where a message resumes it
// (interrupted; sessionResumable). A stopped or failed one is refused a message
// (409) until a person reopens it, so it is not started. A single-reply or
// unattended session has no follow-up turn or no goal tools, and one under a
// launch profile has no goal tools.
func (a *SessionAPI) goalKickable(ctx context.Context, row sqlc.Session) bool {
	if !sessionResumable(row.Status) {
		return false
	}
	return a.goalKickEligible(ctx, row)
}

// goalKickEligible is the part of goalKickable that does not depend on the
// status.
func (a *SessionAPI) goalKickEligible(ctx context.Context, row sqlc.Session) bool {
	if row.SingleReply || row.Unattended {
		return false
	}
	p, err := a.storedProfile(ctx, row.ID)
	return err == nil && !p.set()
}

var (
	// kickSettleTimeout bounds how long a kick waits for a running turn to end.
	kickSettleTimeout = 60 * time.Second
	// kickPollEvery is how often it looks.
	kickPollEvery = 50 * time.Millisecond
)

// kickGoal starts the idle agent of the session on g, which by (a person)
// just set or approved. It never fails the caller: the work runs after the
// response, tracked by the runner so a shutdown waits for it, and a refusal is
// logged and stored as a goal_kick_failed notice. A stopped or failed session
// is left alone and says nothing. A session mid-turn (running or queued) is
// waited for, up to kickSettleTimeout, to be idle again; the turn that was
// running already had the goal through the live push, and the person's prompt
// follows it.
//
// Just before it sends, the kick reads the goal again and sends only if it is
// still active at the version that started it: a clear, an agent's outcome or
// a newer edit during the wait or the send's own delay means the prompt would
// be stale, and a newer edit has its own kick.
//
// Two quick changes each send their own prompt; the second reaches sendMessage
// while the first turn runs, and is queued behind it as any follow-up is, with
// the edited goal. Each prompt carries an idempotency key of the goal's
// version, so a repeat of one version sends nothing twice.
func (a *SessionAPI) kickGoal(ctx context.Context, projectID, sessionID string, g *SessionGoal, by string) {
	if g == nil || g.Status != GoalActive {
		return
	}
	cid, err := parseUUID(sessionID)
	if err != nil {
		return
	}
	row, err := a.q.GetSession(ctx, cid)
	if err != nil || !a.goalKickEligible(ctx, row) {
		return
	}
	waiting := sessionInFlightStatus(row.Status)
	if !waiting && !sessionResumable(row.Status) {
		return
	}
	in := &SendConversationMessageInput{ProjectID: projectID, SessionID: sessionID}
	in.Body.IdempotencyKey = "goal-" + goalVersion(g.UpdatedAt)
	bg := context.WithoutCancel(ctx)
	a.runner.wg.Add(1)
	go func() {
		defer a.runner.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				a.log.Error("session goal: the goal kick panicked", zap.String("session_id", sessionID), zap.Any("panic", r))
			}
		}()
		sendCtx, cancel := context.WithTimeout(bg, goalKickTimeout)
		defer cancel()
		if waiting && !a.waitSettled(sendCtx, cid) {
			return
		}
		if a.goalKickBeforeSend != nil {
			a.goalKickBeforeSend()
		}
		cur, err := a.q.GetSessionGoal(sendCtx, cid)
		if err != nil || cur.Status != GoalActive || !cur.UpdatedAt.Time.Equal(g.UpdatedAt) {
			return
		}
		// Known only once the settle is over: a resume may be what launched it.
		missing := false
		if r := a.runner.activeSession(sessionID); r != nil {
			r.mu.Lock()
			sess := r.session
			r.mu.Unlock()
			missing = goalToolsMissing(sess)
		}
		in.Body.Message = goalKickPrompt(g, !missing)
		if _, err = a.sendMessage(sendCtx, in); err == nil {
			return
		}
		a.log.Warn("session goal: start the agent on the goal failed",
			zap.String("session_id", sessionID), zap.String("by", by), zap.Error(err))
		n := SessionNotice{Code: NoticeGoalKickFailed, Text: "Could not start the agent on the goal: " + kickReason(err)}
		// A fresh context: sendCtx may be the very thing that expired.
		nctx, ncancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer ncancel()
		if r := a.runner.activeSession(sessionID); r != nil {
			r.notice(n)
		} else if row, err := a.q.GetSession(nctx, cid); err == nil {
			a.storedNotice(nctx, row, n)
		}
		a.wakeStream(sessionID)
	}()
}

// waitSettled waits, up to kickSettleTimeout, for the session to be resumable
// (idle, or interrupted): false when it never is, or ends stopped or failed.
func (a *SessionAPI) waitSettled(ctx context.Context, id pgtype.UUID) bool {
	deadline := time.Now().Add(kickSettleTimeout)
	for {
		row, err := a.q.GetSession(ctx, id)
		if err != nil {
			return false
		}
		switch {
		case sessionResumable(row.Status):
			return true
		case !sessionInFlightStatus(row.Status), time.Now().After(deadline):
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(kickPollEvery):
		}
	}
}

// kickReason is err as a short reason for a notice.
func kickReason(err error) string { return cutRunes(err.Error(), 200) }
