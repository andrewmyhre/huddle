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
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// A session's goal (IMM-3057, epic IMM-2949): a short objective and free-text
// criteria that say it is done. The people in the session set, edit and clear
// it at any time; an agent may only propose one (a later story), and records
// that it is met or blocked through RecordGoalOutcome, which has no route.
//
// The routes take the right sending a prompt takes (AgentMessages: Create),
// and the caller must be a participant of the session, as for a message. Every
// change stores a notice (goal_changed) in the session's stream, so the other
// people watching it see the change at once; GET is the truth, the notice's
// text only says what happened.

// ConversationGoalPath reads, sets or clears a session's goal.
const ConversationGoalPath = ConversationPath + "/goal"

// ConversationGoalProposalApprovePath and ConversationGoalProposalRejectPath
// decide the session's pending goal proposal (IMM-3060).
const (
	ConversationGoalProposalApprovePath = ConversationGoalPath + "/proposal/approve"
	ConversationGoalProposalRejectPath  = ConversationGoalPath + "/proposal/reject"
)

// NoticeGoalProposed is the notice stored in a session's stream when an agent
// proposes a goal, and when a person rejects the proposal. An approval stores
// goal_changed, as any other setting of the goal does.
const NoticeGoalProposed = "goal_proposed"

// NoticeGoalChanged is the notice stored in a session's stream when its goal
// is set, edited, cleared, met or blocked.
const NoticeGoalChanged = "goal_changed"

// The goal's statuses.
const (
	GoalActive  = "active"
	GoalMet     = "met"
	GoalBlocked = "blocked"
	GoalCleared = "cleared"
)

const (
	// maxGoalObjective is the longest objective, in characters.
	maxGoalObjective = 300
	// maxGoalText is the longest criteria, evidence or reason, in characters.
	maxGoalText = 4000
	// maxGoalNote is the longest note on a proposal, in characters.
	maxGoalNote = 1000
)

// ErrNoActiveGoal is RecordGoalOutcome's answer for a session with no active
// goal: it has none, it was cleared, or an outcome is already recorded.
var ErrNoActiveGoal = errors.New("the session has no active goal")

// GoalInput is a goal as a create or a PUT gives it.
type GoalInput struct {
	Objective string `json:"objective" maxLength:"1000" doc:"What the session is to achieve: trimmed, then 1 to 300 characters with no newline or other control character (422 otherwise)."`
	Criteria  string `json:"criteria,omitempty" required:"false" maxLength:"20000" doc:"Free text that says when the objective is done: trimmed, at most 4000 characters, newlines allowed, no other control character. Optional."`
}

// SessionGoal is a session's goal as it is stored.
type SessionGoal struct {
	Objective string    `json:"objective" doc:"What the session is to achieve."`
	Criteria  string    `json:"criteria" doc:"Free text that says when the objective is done. May be empty."`
	Status    string    `json:"status" enum:"active,met,blocked,cleared" doc:"active: being worked on. met: the agent reports it done, with evidence. blocked: the agent reports it cannot go on, with a reason. cleared: a person cleared it; the objective is kept for the record."`
	Evidence  string    `json:"evidence" doc:"The agent's evidence that the goal is met. Empty unless status is met."`
	Reason    string    `json:"reason" doc:"The agent's reason it is blocked. Empty unless status is blocked."`
	UpdatedBy string    `json:"updated_by" doc:"Who made the last change: a person's id, or the agent that recorded the outcome."`
	UpdatedAt time.Time `json:"updated_at" doc:"When the goal last changed."`
}

func goalFromRow(g sqlc.SessionGoal) *SessionGoal {
	return &SessionGoal{
		Objective: g.Objective, Criteria: g.Criteria, Status: g.Status, Evidence: g.Evidence,
		Reason: g.Reason, UpdatedBy: g.UpdatedBy, UpdatedAt: g.UpdatedAt.Time,
	}
}

// GoalProposal is a goal an agent proposes (IMM-3060): pending until a person
// approves or rejects it, and nothing about the goal changes before.
type GoalProposal struct {
	Objective  string    `json:"objective" doc:"What the agent proposes the session achieve."`
	Criteria   string    `json:"criteria" doc:"Free text that says when the objective is done. May be empty."`
	Note       string    `json:"note" doc:"Why the agent proposes it. May be empty."`
	ProposedBy string    `json:"proposed_by" doc:"Who proposed it: the agent."`
	ProposedAt time.Time `json:"proposed_at" doc:"When it was proposed. It is the proposal's version: approve and reject send it back, and a proposal replaced since is refused (409)."`
}

func proposalFromRow(p sqlc.SessionGoalProposal) *GoalProposal {
	return &GoalProposal{Objective: p.Objective, Criteria: p.Criteria, Note: p.Note, ProposedBy: p.ProposedBy, ProposedAt: p.ProposedAt.Time}
}

// SessionGoalInput names a session.
type SessionGoalInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
}

// SetSessionGoalInput is the request of PUT .../conversations/{conversationID}/goal.
type SetSessionGoalInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	Body      GoalInput
}

// SessionGoalOutput is the response of the goal routes.
type SessionGoalOutput struct {
	Body struct {
		Goal     *SessionGoal  `json:"goal" doc:"The goal, or null when the session never had one."`
		Proposal *GoalProposal `json:"proposal" doc:"The goal an agent proposed that no person has decided yet, or null (IMM-3060). It changes nothing until approved."`
	}
}

// checkedGoal trims and validates a goal, or says why not (422, naming the
// field).
func checkedGoal(g GoalInput) (objective, criteria string, err error) {
	objective = strings.TrimSpace(g.Objective)
	criteria = strings.TrimSpace(g.Criteria)
	bad := func(field, msg string) error {
		return huma.Error422UnprocessableEntity(msg, &huma.ErrorDetail{Location: "body." + field, Message: msg})
	}
	switch {
	case objective == "":
		return "", "", bad("objective", "objective must not be empty")
	case utf8.RuneCountInString(objective) > maxGoalObjective:
		return "", "", bad("objective", "objective must be at most 300 characters")
	case strings.IndexFunc(objective, unicode.IsControl) >= 0:
		return "", "", bad("objective", "objective must not contain a newline or other control character")
	case utf8.RuneCountInString(criteria) > maxGoalText:
		return "", "", bad("criteria", "criteria must be at most 4000 characters")
	case strings.IndexFunc(criteria, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' }) >= 0:
		return "", "", bad("criteria", "criteria must not contain a control character other than a newline or a tab")
	}
	return objective, criteria, nil
}

// goalNotice stores the goal_changed notice with text. A session with a live
// run here takes it through the run (IMM-3058): the run numbers its own events
// and a notice written straight to the log would take a seq the run then
// writes, so one of the two would be lost. A session with no run has it stored
// directly, as before.
func (a *SessionAPI) goalNotice(ctx context.Context, row sqlc.Session, n SessionNotice) {
	n.Code = NoticeGoalChanged
	n.Detail = cutRunes(n.Detail, maxGoalText)
	if r := a.runner.activeSession(uuidString(row.ID)); r != nil {
		r.notice(n)
		return
	}
	a.storedNotice(ctx, row, n)
}

// The goal notices' actions (SessionNotice.Action).
const (
	GoalActionSet      = "set"
	GoalActionChanged  = "changed"
	GoalActionCleared  = "cleared"
	GoalActionApproved = "approved"
	GoalActionRejected = "rejected"
	GoalActionProposed = "proposed"
)

// actorLabel is the name a notice gives a person: the directory name as a
// message's sender is named (senderLabel), "an automated client" for a token.
func (a *SessionAPI) actorLabel(ctx context.Context, by string) string {
	if strings.HasPrefix(by, db.TokenSubjectPrefix) {
		return senderAutomated
	}
	if a.runner.names == nil {
		return senderUnknown
	}
	rows, err := a.runner.names(ctx, []string{by})
	if err != nil {
		a.log.Warn("session goal: read the actor's name failed", zap.Error(err))
		return senderUnknown
	}
	for _, u := range rows {
		if u.Subject == by {
			return senderLabel(u)
		}
	}
	return senderUnknown
}

// personGoalNotice is the notice of a person's change of the goal: the text
// names them, "<name> <verb> ...", and the notice carries who and what.
func (a *SessionAPI) personGoalNotice(ctx context.Context, row sqlc.Session, by, action, text, detail string) {
	a.goalNotice(ctx, row, SessionNotice{Text: a.actorLabel(ctx, by) + " " + text, Action: action, Actor: by, Detail: detail})
}

// goalOwnerSession is the session for a change of its goal: only the person
// who started it or a Project Manager may change it (requireStarter), not any
// participant. A project token may change the goal only of a session it
// started, as an own-only caller reaches only its own sessions; another's is
// 403 whatever the token's scope.
func (a *SessionAPI) goalOwnerSession(ctx context.Context, projectRaw, idRaw, by string) (sqlc.Session, error) {
	row, err := a.projectSession(ctx, projectRaw, idRaw)
	if err != nil {
		return row, err
	}
	if _, viaToken := TokenFromContext(ctx); viaToken && row.CreatedBy != by {
		return row, huma.Error403Forbidden("a token can change the goal only of a session it started")
	}
	return row, a.requireStarter(ctx, row)
}

// GetGoal is GET .../conversations/{conversationID}/goal.
func (a *SessionAPI) GetGoal(ctx context.Context, in *SessionGoalInput) (*SessionGoalOutput, error) {
	row, err := a.participantSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	g, err := a.q.GetSessionGoal(ctx, row.ID)
	out := &SessionGoalOutput{}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, a.internal(ctx, "read session goal", err)
	default:
		out.Body.Goal = goalFromRow(g)
	}
	if err := a.fillProposal(ctx, row.ID, out); err != nil {
		return nil, err
	}
	return out, nil
}

// fillProposal sets out's pending proposal.
func (a *SessionAPI) fillProposal(ctx context.Context, id pgtype.UUID, out *SessionGoalOutput) error {
	p, err := a.q.GetSessionGoalProposal(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		out.Body.Proposal = nil
	case err != nil:
		return a.internal(ctx, "read session goal proposal", err)
	default:
		out.Body.Proposal = proposalFromRow(p)
	}
	return nil
}

// SetGoal is PUT .../conversations/{conversationID}/goal: it sets the goal or
// replaces it, and the status is active again with no evidence or reason.
func (a *SessionAPI) SetGoal(ctx context.Context, in *SetSessionGoalInput) (*SessionGoalOutput, error) {
	defer a.wakeStream(in.SessionID)
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	row, err := a.goalOwnerSession(ctx, in.ProjectID, in.SessionID, by)
	if err != nil {
		return nil, err
	}
	objective, criteria, err := checkedGoal(in.Body)
	if err != nil {
		return nil, err
	}
	action := GoalActionSet
	unchanged := false
	if cur, err := a.q.GetSessionGoal(ctx, row.ID); err == nil && cur.Status == GoalActive {
		action = GoalActionChanged
		// The same goal again is not a new one to start on (IMM-3072).
		unchanged = cur.Objective == objective && cur.Criteria == criteria
	}
	g, err := a.q.SetSessionGoal(ctx, sqlc.SetSessionGoalParams{SessionID: row.ID, Objective: objective, Criteria: criteria, UpdatedBy: by})
	if err != nil {
		return nil, a.internal(ctx, "set session goal", err)
	}
	verb := "set"
	if action == GoalActionChanged {
		verb = "changed"
	}
	a.personGoalNotice(ctx, row, by, action, verb+" the goal: "+objective, criteria)
	a.pushGoal(ctx, in.SessionID, goalFromRow(g))
	if !unchanged {
		a.kickGoal(ctx, in.ProjectID, in.SessionID, goalFromRow(g), by)
	}
	a.log.Info("session goal set",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.String("by", by))
	out := &SessionGoalOutput{}
	out.Body.Goal = goalFromRow(g)
	if err := a.fillProposal(ctx, row.ID, out); err != nil {
		return nil, err
	}
	return out, nil
}

// ClearGoal is DELETE .../conversations/{conversationID}/goal: the status
// becomes cleared. Clearing a goal that is cleared, or that never was, changes
// nothing.
func (a *SessionAPI) ClearGoal(ctx context.Context, in *SessionGoalInput) (*SessionGoalOutput, error) {
	defer a.wakeStream(in.SessionID)
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	row, err := a.goalOwnerSession(ctx, in.ProjectID, in.SessionID, by)
	if err != nil {
		return nil, err
	}
	out := &SessionGoalOutput{}
	if err := a.fillProposal(ctx, row.ID, out); err != nil {
		return nil, err
	}
	cur, err := a.q.GetSessionGoal(ctx, row.ID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return out, nil
	case err != nil:
		return nil, a.internal(ctx, "read session goal", err)
	case cur.Status == GoalCleared:
		out.Body.Goal = goalFromRow(cur)
		return out, nil
	}
	g, err := a.q.ClearSessionGoal(ctx, sqlc.ClearSessionGoalParams{SessionID: row.ID, UpdatedBy: by})
	if err != nil {
		return nil, a.internal(ctx, "clear session goal", err)
	}
	a.goalNotice(ctx, row, SessionNotice{Text: "Goal cleared", Action: GoalActionCleared, Actor: by})
	a.pushGoal(ctx, in.SessionID, goalFromRow(g))
	out.Body.Goal = goalFromRow(g)
	return out, nil
}

// RecordGoalOutcome records that the session's active goal, the one whose
// UpdatedAt is expected, is met (status
// GoalMet, text the evidence) or blocked (GoalBlocked, text the reason), by
// the agent named by (IMM-3057). It is the harness's entry, so it has no route:
// an agent proposes and reports, a person decides what the goal is. It stores
// the goal_changed notice and wakes the session's streams. ErrNoActiveGoal
// when the session has no active goal of that version: none, cleared, already
// recorded, or edited since the report's goal was read, so a late report never
// revives a cleared goal or lands on a newer one.
func (a *SessionAPI) RecordGoalOutcome(ctx context.Context, sessionID pgtype.UUID, expected time.Time, status, text, by string) (SessionGoal, error) {
	if status != GoalMet && status != GoalBlocked {
		return SessionGoal{}, errors.New("a goal outcome is met or blocked")
	}
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return SessionGoal{}, errors.New("a goal outcome needs its evidence or reason")
	case utf8.RuneCountInString(text) > maxGoalText:
		return SessionGoal{}, errors.New("a goal's evidence or reason is at most 4000 characters")
	case strings.ContainsRune(text, 0):
		return SessionGoal{}, errors.New("a goal's evidence or reason must not contain NUL")
	case by == "":
		return SessionGoal{}, errors.New("a goal outcome needs who recorded it")
	}
	p := sqlc.RecordSessionGoalOutcomeParams{SessionID: sessionID, Status: status, UpdatedBy: by, ExpectedUpdatedAt: pgtype.Timestamptz{Time: expected, Valid: true}}
	if status == GoalMet {
		p.Evidence = text
	} else {
		p.Reason = text
	}
	g, err := a.q.RecordSessionGoalOutcome(ctx, p)
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionGoal{}, ErrNoActiveGoal
	}
	if err != nil {
		return SessionGoal{}, err
	}
	defer a.wakeStream(uuidString(sessionID))
	if row, err := a.q.GetSession(ctx, sessionID); err == nil {
		n := SessionNotice{Text: "The agent reported the goal met", Action: status, Detail: text}
		if status == GoalBlocked {
			n.Text = "The agent reported the goal blocked: " + cutRunes(text, 200)
		}
		a.goalNotice(ctx, row, n)
	} else {
		a.log.Warn("session goal: read the session for its notice failed", zap.String("session_id", uuidString(sessionID)), zap.Error(err))
	}
	return *goalFromRow(g), nil
}

// cutRunes is s cut to at most n characters, with "..." when it was cut.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "..."
}
