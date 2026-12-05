package server

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// A goal an agent proposes (IMM-3060, epic IMM-2949). The owner's goal is the
// owner's: the agent may only propose one, through its goal_propose tool, and
// the proposal waits as the session's one pending proposal (a newer one
// replaces it). Nothing about the goal changes until a person approves it, and
// approving applies it exactly as that person's PUT would (a new version, the
// run is told). The harness has no way to approve: the two routes below are
// the only way, and they have the right PUT has (goalOwnerSession).

// GoalProposalDecisionInput is the request of POST .../goal/proposal/approve
// and .../reject.
type GoalProposalDecisionInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	Body      struct {
		ProposedAt time.Time `json:"proposed_at" doc:"The proposed_at of the proposal the person was shown (GET .../goal). A proposal replaced since is not decided by mistake: 409."`
	}
}

// checkedProposal trims and validates a proposal: a goal's limits, and a note
// of at most 1000 characters under the criteria's rule for control characters.
func checkedProposal(objective, criteria, note string) (o, c, n string, err error) {
	if o, c, err = checkedGoal(GoalInput{Objective: objective, Criteria: criteria}); err != nil {
		return "", "", "", err
	}
	n = strings.TrimSpace(note)
	switch {
	case utf8.RuneCountInString(n) > maxGoalNote:
		return "", "", "", errors.New("a goal proposal's note is at most 1000 characters")
	case strings.IndexFunc(n, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' }) >= 0:
		return "", "", "", errors.New("a goal proposal's note must not contain a control character other than a newline or a tab")
	}
	return o, c, n, nil
}

// RecordGoalProposal stores the goal the agent named by proposes for the
// session, replacing a pending one, stores the goal_proposed notice and wakes
// the session's streams. It is the harness's entry, so it has no route and
// never touches the goal. A proposal that breaks the limits is an error; one
// equal to the active goal is ErrGoalProposalRedundant.
func (a *SessionAPI) RecordGoalProposal(ctx context.Context, sessionID pgtype.UUID, objective, criteria, note, by string) error {
	if by == "" {
		return errors.New("a goal proposal needs who proposed it")
	}
	objective, criteria, note, err := checkedProposal(objective, criteria, note)
	if err != nil {
		return err
	}
	switch g, err := a.q.GetSessionGoal(ctx, sessionID); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return err
	case g.Status == GoalActive && g.Objective == objective && g.Criteria == criteria:
		return ErrGoalProposalRedundant
	}
	if _, err := a.q.SetSessionGoalProposal(ctx, sqlc.SetSessionGoalProposalParams{SessionID: sessionID, Objective: objective, Criteria: criteria, Note: note, ProposedBy: by}); err != nil {
		return err
	}
	defer a.wakeStream(uuidString(sessionID))
	if row, err := a.q.GetSession(ctx, sessionID); err == nil {
		a.proposalNotice(ctx, row, SessionNotice{Text: "The agent proposed a goal: " + cutRunes(objective, 200), Action: GoalActionProposed, Detail: criteria})
	} else {
		a.log.Warn("session goal: read the session for its notice failed", zap.String("session_id", uuidString(sessionID)), zap.Error(err))
	}
	return nil
}

// ErrGoalProposalRedundant is RecordGoalProposal's answer for a proposal that
// is the active goal already.
var ErrGoalProposalRedundant = errors.New("the proposed goal is the active goal")

// proposalNotice stores the goal_proposed notice, through the run when the
// session has one for the reason goalNotice gives.
func (a *SessionAPI) proposalNotice(ctx context.Context, row sqlc.Session, n SessionNotice) {
	n.Code = NoticeGoalProposed
	n.Detail = cutRunes(n.Detail, maxGoalText)
	if r := a.runner.activeSession(uuidString(row.ID)); r != nil {
		r.notice(n)
		return
	}
	a.storedNotice(ctx, row, n)
}

// conflictingProposal is the 409 for a decision about a proposal that is not
// the pending one the person saw: replaced since, or already decided.
func (a *SessionAPI) conflictingProposal() error {
	return huma.Error409Conflict("the goal proposal was replaced or already decided: read the goal again")
}

// ApproveGoalProposal is POST .../goal/proposal/approve: the pending proposal
// becomes the goal, as the approver's PUT would set it (status active, no
// evidence or reason, a new version), and is pushed to the run.
func (a *SessionAPI) ApproveGoalProposal(ctx context.Context, in *GoalProposalDecisionInput) (*SessionGoalOutput, error) {
	defer a.wakeStream(in.SessionID)
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	row, err := a.goalOwnerSession(ctx, in.ProjectID, in.SessionID, by)
	if err != nil {
		return nil, err
	}
	g, err := a.q.ApproveSessionGoalProposal(ctx, sqlc.ApproveSessionGoalProposalParams{SessionID: row.ID, ProposedAt: pgtype.Timestamptz{Time: in.Body.ProposedAt, Valid: true}, UpdatedBy: by})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, a.conflictingProposal()
	}
	if err != nil {
		return nil, a.internal(ctx, "approve session goal proposal", err)
	}
	a.personGoalNotice(ctx, row, by, GoalActionApproved, "approved the agent's goal: "+g.Objective, g.Criteria)
	a.pushGoal(ctx, in.SessionID, goalFromRow(g))
	a.kickGoal(ctx, in.ProjectID, in.SessionID, goalFromRow(g), by)
	a.log.Info("session goal proposal approved",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.String("by", by))
	out := &SessionGoalOutput{}
	out.Body.Goal = goalFromRow(g)
	return out, nil
}

// RejectGoalProposal is POST .../goal/proposal/reject: the pending proposal is
// discarded and the goal is not touched.
func (a *SessionAPI) RejectGoalProposal(ctx context.Context, in *GoalProposalDecisionInput) (*SessionGoalOutput, error) {
	defer a.wakeStream(in.SessionID)
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	row, err := a.goalOwnerSession(ctx, in.ProjectID, in.SessionID, by)
	if err != nil {
		return nil, err
	}
	p, err := a.q.DeleteSessionGoalProposal(ctx, sqlc.DeleteSessionGoalProposalParams{SessionID: row.ID, ProposedAt: pgtype.Timestamptz{Time: in.Body.ProposedAt, Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, a.conflictingProposal()
	}
	if err != nil {
		return nil, a.internal(ctx, "reject session goal proposal", err)
	}
	a.proposalNotice(ctx, row, SessionNotice{Text: a.actorLabel(ctx, by) + " rejected the agent's proposed goal", Action: GoalActionRejected, Actor: by, Detail: cutRunes(p.Objective, maxGoalObjective)})
	a.log.Info("session goal proposal rejected",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.String("by", by))
	out := &SessionGoalOutput{}
	if g, err := a.q.GetSessionGoal(ctx, row.ID); err == nil {
		out.Body.Goal = goalFromRow(g)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, a.internal(ctx, "read session goal", err)
	}
	return out, nil
}

// recordGoalProposal handles the harness's GoalProposal. An unattended run has
// no such tool and is not asked; one that sends it is dropped. A proposal that
// breaks the limits or is the active goal already is dropped with a log.
func (r *sessionRun) recordGoalProposal(p *harnessv1.GoalProposal) {
	if r.unattended || r.c.goalProposal == nil {
		r.log.Warn("session: a goal proposal from a run that does not take them was dropped")
		return
	}
	ctx, cancel := context.WithTimeout(r.ctx, labWriteTimeout)
	defer cancel()
	err := r.c.goalProposal(ctx, r.id, r.scrub.text(p.GetObjective()), r.scrub.text(p.GetCriteria()), r.scrub.text(p.GetNote()), goalOutcomeBy)
	switch {
	case err == nil:
	case errors.Is(err, ErrGoalProposalRedundant):
		r.log.Info("session: a goal proposal equal to the active goal was dropped")
	default:
		r.log.Warn("session: a goal proposal was dropped", zap.Error(err))
	}
}
