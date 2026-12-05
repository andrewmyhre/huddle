package server

import (
	"context"
	"strings"
	"time"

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
func goalKickPrompt(g *SessionGoal) string {
	var b strings.Builder
	b.WriteString("The goal was set: " + g.Objective + ".")
	if g.Criteria != "" {
		b.WriteString("\nCriteria:\n" + g.Criteria + "\n")
	} else {
		b.WriteString(" ")
	}
	b.WriteString("Work toward it now; check the criteria and report with goal_report when it is met or blocked.")
	return b.String()
}

// goalKickable says whether the agent of row, as it is now, is idle: waiting
// for its next message (idle) or ended where a message resumes it
// (interrupted; sessionResumable). A running or queued session is mid-turn, and
// the goal pushed to it reaches it at its next stop. A stopped or failed one
// is refused a message (409) until a person reopens it, so it is not started.
// A single-reply or unattended session has no follow-up turn or no goal tools,
// and one under a launch profile has no goal tools.
func (a *SessionAPI) goalKickable(ctx context.Context, row sqlc.Session) bool {
	if !sessionResumable(row.Status) || row.SingleReply || row.Unattended {
		return false
	}
	p, err := a.storedProfile(ctx, row.ID)
	return err == nil && !p.set()
}

// kickGoal starts the idle agent of the session on g, which by (a person)
// just set or approved. It never fails the caller: the work runs after the
// response, tracked by the runner so a shutdown waits for it, and a refusal is
// logged and stored as a goal_kick_failed notice. A session that is not idle
// is left alone and says nothing.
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
	if err != nil || !a.goalKickable(ctx, row) {
		return
	}
	in := &SendConversationMessageInput{ProjectID: projectID, SessionID: sessionID}
	in.Body.Message = goalKickPrompt(g)
	in.Body.IdempotencyKey = "goal-" + goalVersion(g.UpdatedAt)
	bg := context.WithoutCancel(ctx)
	a.runner.wg.Add(1)
	go func() {
		defer a.runner.wg.Done()
		bg, cancel := context.WithTimeout(bg, goalKickTimeout)
		defer cancel()
		_, err := a.sendMessage(bg, in)
		if err == nil {
			return
		}
		a.log.Warn("session goal: start the agent on the goal failed",
			zap.String("session_id", sessionID), zap.String("by", by), zap.Error(err))
		n := SessionNotice{Code: NoticeGoalKickFailed, Text: "Could not start the agent on the goal: " + kickReason(err)}
		if r := a.runner.activeSession(sessionID); r != nil {
			r.notice(n)
		} else if row, err := a.q.GetSession(bg, cid); err == nil {
			a.storedNotice(bg, row, n)
		}
		a.wakeStream(sessionID)
	}()
}

// kickReason is err as a short reason for a notice.
func kickReason(err error) string { return cutRunes(err.Error(), 200) }
