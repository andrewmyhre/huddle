package server

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Collaborative sessions (IMM-2606, epic IMM-2604): the people in a
// session, the invitations that bring them in, and what each may do.
//
// The model. A session a person starts has an owner row in
// session_participants (a trigger inserts it with the session, and
// migration 000028 backfilled the existing ones); the owner is always
// joined. Anyone else is invited by a participant and must join or dismiss.
// Only people are participants: a project token is not, so a session a
// token starts has no participants at all. No new role or permission exists:
// the Casbin roles still decide who may use the session routes in a
// project, and participation narrows that to the people in the session.
//
// What a caller may do in a session a person started (a token's is
// unchanged, see sessionAccess):
//
//   - the starter, a joined participant, or a Project Manager (a caller
//     that holds AgentConversations: Delete, which every role above one
//     inherits) may send a message, answer a permission prompt or a
//     question, cancel or send now, stop and resume, compact, redirect, move
//     a queued message, and invite;
//   - only the starter or a Project Manager may turn Auto or Auto-accept
//     edits on, remove a participant and delete (the delete route's own
//     permission already is a Project Manager's; rename, IMM-2610, is to use
//     requireStarter);
//   - anyone who reads the project may read the session, and an invited
//     person may join or dismiss.
//
// The Project Manager is a floor, not a participant: a manager who is not in
// a session may act in it (as they could delete it) but it is not in their
// "mine" list until they join.

// participant roles and states, as stored.
const (
	ParticipantOwner       = "owner"
	ParticipantRoleMember  = "participant"
	ParticipantInvited     = "invited"
	ParticipantJoined      = "joined"
	ParticipantLeft        = "left"
	ParticipantDismissed   = "dismissed"
	maxMentionsPerMessage  = 20
	maxInvitationList      = 100
	maxInvitationMessage   = 500
	maxParticipantSubjects = 255
)

// manageSessionPermission is what makes a caller a Project Manager for a
// session: the permission to delete one, held by a Project Manager and every
// role above it and by no project token role (docs/roles.md).
var manageSessionPermission = Permission{Resource: AgentConversations, Verb: Delete}

// memberPermission is what makes a person a member of a project for an
// invitation: they can read its sessions.
var memberPermission = Permission{Resource: AgentConversations, Verb: Read}

// participantQueries is the storage of the participants model;
// *sqlc.Queries satisfies it.
type participantQueries interface {
	GetSessionParticipant(ctx context.Context, arg sqlc.GetSessionParticipantParams) (sqlc.SessionParticipant, error)
	ListSessionParticipants(ctx context.Context, sessionID pgtype.UUID) ([]sqlc.SessionParticipant, error)
	InviteSessionParticipant(ctx context.Context, arg sqlc.InviteSessionParticipantParams) (sqlc.InviteSessionParticipantRow, error)
	JoinSession(ctx context.Context, arg sqlc.JoinSessionParams) (sqlc.JoinSessionRow, error)
	DismissSessionInvitation(ctx context.Context, arg sqlc.DismissSessionInvitationParams) (sqlc.DismissSessionInvitationRow, error)
	LeaveSession(ctx context.Context, arg sqlc.LeaveSessionParams) (sqlc.LeaveSessionRow, error)
	RemoveSessionParticipant(ctx context.Context, arg sqlc.RemoveSessionParticipantParams) (sqlc.RemoveSessionParticipantRow, error)
	InsertSessionMentions(ctx context.Context, arg sqlc.InsertSessionMentionsParams) error
	ListSessionMentions(ctx context.Context, sessionID pgtype.UUID) ([]sqlc.SessionMessageMention, error)
	ListSessionInvitations(ctx context.Context, arg sqlc.ListSessionInvitationsParams) ([]sqlc.ListSessionInvitationsRow, error)
}

// sessionAccess is what a caller is in one session.
type sessionAccess struct {
	// starter: the person who started it.
	starter bool
	// participant: the starter, or a joined participant.
	participant bool
	// manager: holds AgentConversations: Delete in the project.
	manager bool
}

// tokenSession reports whether the session is outside the participants
// model: a project token started it (so it has no participants), nobody is
// recorded as having started it (a row with an empty created_by, which the
// owner trigger skips too), or the caller is a token (a token is never a
// participant). Those keep the role checks of the route alone.
func tokenSession(ctx context.Context, row sqlc.Session) bool {
	if _, viaToken := TokenFromContext(ctx); viaToken {
		return true
	}
	return row.CreatedBy == "" || strings.HasPrefix(row.CreatedBy, "token:")
}

// sessionAccessOf reads what by is in row.
func (a *SessionAPI) sessionAccessOf(ctx context.Context, row sqlc.Session, by string) (sessionAccess, error) {
	acc := sessionAccess{starter: row.CreatedBy == by}
	acc.participant = acc.starter
	if !acc.starter {
		p, err := a.q.GetSessionParticipant(ctx, sqlc.GetSessionParticipantParams{SessionID: row.ID, UserID: by})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return acc, a.internal(ctx, "read participant", err)
		default:
			acc.participant = p.State == ParticipantJoined
		}
	}
	acc.manager = a.mayHold(ctx, by, row.ProjectID, manageSessionPermission)
	return acc, nil
}

// errNotInSession is the 403 for a caller who is not in the session.
func errNotInSession() error {
	return huma.Error403Forbidden("you are not a participant of this session: ask to be invited, or join it if you were")
}

// requireParticipant answers 403 unless the caller may act in the session:
// the starter, a joined participant or a Project Manager. A project token,
// and any caller of a session a token started, pass: those are the
// routes' role checks alone.
func (a *SessionAPI) requireParticipant(ctx context.Context, row sqlc.Session) error {
	if tokenSession(ctx, row) {
		return nil
	}
	by, ok := actorFromContext(ctx)
	if !ok {
		return huma.Error401Unauthorized("not signed in")
	}
	acc, err := a.sessionAccessOf(ctx, row, by)
	if err != nil {
		return err
	}
	if acc.participant || acc.manager {
		return nil
	}
	return errNotInSession()
}

// requireStarter answers 403 unless the caller is the starter or a Project
// Manager, as requireParticipant treats tokens.
func (a *SessionAPI) requireStarter(ctx context.Context, row sqlc.Session) error {
	if tokenSession(ctx, row) {
		return nil
	}
	by, ok := actorFromContext(ctx)
	if !ok {
		return huma.Error401Unauthorized("not signed in")
	}
	acc, err := a.sessionAccessOf(ctx, row, by)
	if err != nil {
		return err
	}
	if acc.starter || acc.manager {
		return nil
	}
	return huma.Error403Forbidden("only the person who started this session or a Project Manager may do this")
}

// mayInvite reports whether the person by may invite others to row: a
// participant, or a Project Manager (the only way into a session a token
// started, which has no participants).
func (a *SessionAPI) mayInvite(ctx context.Context, row sqlc.Session, by string) (bool, error) {
	acc, err := a.sessionAccessOf(ctx, row, by)
	if err != nil {
		return false, err
	}
	return acc.participant || acc.manager, nil
}

// isProjectMember reports whether the person sub can read project's
// sessions, which is what being a member of it means for an invitation.
func (a *SessionAPI) isProjectMember(ctx context.Context, sub string, project pgtype.UUID) bool {
	return a.mayHold(ctx, sub, project, memberPermission)
}

// validSubject is the shape of a person's id: non-blank, as long as a
// binding's subject may be, and not a project token's or a sub-agent's
// (subagentSubjectPrefix, IMM-3096).
func validSubject(s string) bool {
	return s != "" && strings.TrimSpace(s) == s && utf8.RuneCountInString(s) <= maxParticipantSubjects &&
		!strings.HasPrefix(s, "token:") && !strings.HasPrefix(s, subagentSubjectPrefix) && !strings.ContainsRune(s, 0)
}

// Participant is one person in a session.
type Participant struct {
	UserID    string     `json:"user_id" doc:"The person's id, an OIDC subject: resolve it to a name with GET /api/v1/users."`
	Role      string     `json:"role" enum:"owner,participant" doc:"owner: the person who started the session. participant: anyone invited."`
	State     string     `json:"state" enum:"joined,invited" doc:"joined (the owner always is), or invited: offered and not yet answered, 'not joined yet'. A person who left or dismissed is not listed."`
	InvitedBy string     `json:"invited_by" doc:"Who invited them: a person's id. Empty for the owner."`
	InvitedAt time.Time  `json:"invited_at" doc:"When they were invited (when the session started, for the owner)."`
	JoinedAt  *time.Time `json:"joined_at" doc:"When they joined; null while invited."`
}

func participantFrom(p sqlc.SessionParticipant) Participant {
	out := Participant{UserID: p.UserID, Role: p.Role, State: p.State, InvitedBy: p.InvitedBy, InvitedAt: p.InvitedAt.Time}
	if p.JoinedAt.Valid {
		t := p.JoinedAt.Time
		out.JoinedAt = &t
	}
	return out
}

// SessionParticipantsInput names a session, for the participant
// routes that take nothing else.
type SessionParticipantsInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
}

// ListParticipantsOutput is the response of GET .../participants.
type ListParticipantsOutput struct {
	Body struct {
		Participants []Participant  `json:"participants" nullable:"false" doc:"The owner first, then the joined by when they joined, then the invited by when they were invited."`
		You          ParticipantYou `json:"you" doc:"What the caller may do here, so a client shows the right controls; the server enforces every one."`
	}
}

// ParticipantYou is the caller's standing in a session.
type ParticipantYou struct {
	State     string `json:"state" enum:",joined,invited" doc:"The caller's own state: joined (the owner included), invited, or empty when they are neither."`
	CanInvite bool   `json:"can_invite" doc:"The caller may invite: a participant, or a Project Manager. False for a project token."`
	CanManage bool   `json:"can_manage" doc:"The caller may remove participants and turn Auto on: the starter or a Project Manager. Anyone may also cancel an invitation they made themselves."`
}

// ListParticipants is GET .../conversations/{conversationID}/participants.
// It needs AgentConversations: Read, as reading the session does.
func (a *SessionAPI) ListParticipants(ctx context.Context, in *SessionParticipantsInput) (*ListParticipantsOutput, error) {
	row, err := a.session(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	rows, err := a.q.ListSessionParticipants(ctx, row.ID)
	if err != nil {
		return nil, a.internal(ctx, "list participants", err)
	}
	out := &ListParticipantsOutput{}
	out.Body.Participants = make([]Participant, 0, len(rows))
	for _, r := range rows {
		out.Body.Participants = append(out.Body.Participants, participantFrom(r))
	}
	if s, ok := SessionFromContext(ctx); ok {
		acc, err := a.sessionAccessOf(ctx, row, s.UserID)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.UserID == s.UserID {
				out.Body.You.State = r.State
			}
		}
		if acc.participant && out.Body.You.State == "" {
			// A starter whose owner row is missing is still joined.
			out.Body.You.State = ParticipantJoined
		}
		out.Body.You.CanInvite = acc.participant || acc.manager
		out.Body.You.CanManage = acc.starter || acc.manager
	}
	return out, nil
}

// InviteParticipantInput is the request of POST .../participants.
type InviteParticipantInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	Body      struct {
		UserID string `json:"user_id" minLength:"1" maxLength:"255" doc:"The person to invite: a member of the session's project (they can read its conversations)."`
	}
}

// ParticipantOutput is the response of the routes that change one person.
type ParticipantOutput struct {
	Status int
	Body   struct {
		Participant Participant `json:"participant"`
	}
}

// InviteParticipant is POST .../participants. A participant or a Project
// Manager may invite a member of the project. Answers 201 with the person's
// row, also when they already hold a live one (owner, joined or invited),
// which is left as it was and not audited; a person who left or dismissed
// is invited again. 403 for a project token and for a caller outside the
// session; 422 for someone who is not a member, or who is not a person.
func (a *SessionAPI) InviteParticipant(ctx context.Context, in *InviteParticipantInput) (*ParticipantOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a person can invite: a project token is never a participant")
	}
	row, err := a.session(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	allowed, err := a.mayInvite(ctx, row, s.UserID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, errNotInSession()
	}
	target := in.Body.UserID
	if !validSubject(target) {
		return nil, huma.Error422UnprocessableEntity("invalid user_id", &huma.ErrorDetail{Location: "body.user_id", Message: "must be a person's id: not blank, not padded and not a project token"})
	}
	if !a.isProjectMember(ctx, target, row.ProjectID) {
		return nil, huma.Error422UnprocessableEntity("not a member of the project", &huma.ErrorDetail{Location: "body.user_id", Message: "only members of the session's project can be invited"})
	}
	p, err := a.invite(ctx, row, target, s.UserID, pgtype.Int4{})
	if err != nil {
		return nil, a.internal(ctx, "invite participant", err)
	}
	out := &ParticipantOutput{}
	out.Body.Participant = participantFrom(p)
	return out, nil
}

// invite invites target to row, or finds the live row they already hold. It
// does no authorization.
func (a *SessionAPI) invite(ctx context.Context, row sqlc.Session, target, by string, messageN pgtype.Int4) (sqlc.SessionParticipant, error) {
	auditID, err := newUUID()
	if err != nil {
		return sqlc.SessionParticipant{}, err
	}
	defer a.listingChanged(row.ProjectID, target, by)
	r, err := a.q.InviteSessionParticipant(ctx, sqlc.InviteSessionParticipantParams{
		SessionID: row.ID, UserID: target, InvitedBy: by, InviteMessageN: messageN, AuditID: auditID, ProjectID: row.ProjectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return a.q.GetSessionParticipant(ctx, sqlc.GetSessionParticipantParams{SessionID: row.ID, UserID: target})
	}
	if err != nil {
		return sqlc.SessionParticipant{}, err
	}
	a.log.Info("session participant invited",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.String("by", by), zap.String("user_id", target))
	return sqlc.SessionParticipant(r), nil
}

// answerInvitation is what join and dismiss share: the caller's own
// invitation, changed by change, with a repeat of the same answer a no-op.
func (a *SessionAPI) answerInvitation(ctx context.Context, in *SessionParticipantsInput, want string,
	change func(row sqlc.Session, by string, audit pgtype.UUID) (sqlc.SessionParticipant, error)) (*ParticipantOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a person can answer an invitation")
	}
	row, err := a.session(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	auditID, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint audit id", err)
	}
	defer a.listingChanged(row.ProjectID, s.UserID)
	p, err := change(row, s.UserID, auditID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Nothing to change: a repeat answers the same, anything else is a 409.
		cur, gerr := a.q.GetSessionParticipant(ctx, sqlc.GetSessionParticipantParams{SessionID: row.ID, UserID: s.UserID})
		if gerr != nil && !errors.Is(gerr, pgx.ErrNoRows) {
			return nil, a.internal(ctx, "read participant", gerr)
		}
		if gerr == nil && cur.State == want {
			p, err = cur, nil
		} else {
			return nil, huma.Error409Conflict("you have no open invitation to this session")
		}
	}
	if err != nil {
		return nil, a.internal(ctx, "answer invitation", err)
	}
	out := &ParticipantOutput{}
	out.Body.Participant = participantFrom(p)
	return out, nil
}

// JoinSession is POST .../participants/join: the caller accepts their
// invitation and becomes a joined participant. A repeat answers the same.
// 409 when they have no open invitation (they never had one, dismissed it,
// or left).
func (a *SessionAPI) JoinSession(ctx context.Context, in *SessionParticipantsInput) (*ParticipantOutput, error) {
	return a.answerInvitation(ctx, in, ParticipantJoined, func(row sqlc.Session, by string, audit pgtype.UUID) (sqlc.SessionParticipant, error) {
		r, err := a.q.JoinSession(ctx, sqlc.JoinSessionParams{SessionID: row.ID, UserID: by, AuditID: audit, ProjectID: row.ProjectID})
		return sqlc.SessionParticipant(r), err
	})
}

// DismissInvitation is POST .../participants/dismiss: the caller declines
// their invitation. A repeat answers the same; 409 when they have no open
// invitation, and when they have already joined (leave instead).
func (a *SessionAPI) DismissInvitation(ctx context.Context, in *SessionParticipantsInput) (*ParticipantOutput, error) {
	return a.answerInvitation(ctx, in, ParticipantDismissed, func(row sqlc.Session, by string, audit pgtype.UUID) (sqlc.SessionParticipant, error) {
		r, err := a.q.DismissSessionInvitation(ctx, sqlc.DismissSessionInvitationParams{SessionID: row.ID, UserID: by, AuditID: audit, ProjectID: row.ProjectID})
		return sqlc.SessionParticipant(r), err
	})
}

// LeaveSession is POST .../participants/leave: a joined participant
// leaves. A repeat answers the same; 409 for the starter, who stays, and for
// someone who is not a joined participant.
func (a *SessionAPI) LeaveSession(ctx context.Context, in *SessionParticipantsInput) (*ParticipantOutput, error) {
	return a.answerInvitation(ctx, in, ParticipantLeft, func(row sqlc.Session, by string, audit pgtype.UUID) (sqlc.SessionParticipant, error) {
		r, err := a.q.LeaveSession(ctx, sqlc.LeaveSessionParams{SessionID: row.ID, UserID: by, AuditID: audit, ProjectID: row.ProjectID})
		return sqlc.SessionParticipant(r), err
	})
}

// RemoveParticipantInput is the request of DELETE .../participants/{userID}.
type RemoveParticipantInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	UserID    string `path:"userID" doc:"The person's id, as GET .../participants returns it."`
}

// RemoveParticipant is DELETE .../participants/{userID}: it removes a
// participant, or cancels an invitation. 204. The starter or a Project
// Manager may remove anyone but the starter (409); a participant may also
// cancel an invitation they made themselves. 404 when the person has no row.
// The row is deleted, so the person is invited afresh if asked again.
func (a *SessionAPI) RemoveParticipant(ctx context.Context, in *RemoveParticipantInput) (*struct{}, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a person can remove a participant")
	}
	row, err := a.session(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	cur, err := a.q.GetSessionParticipant(ctx, sqlc.GetSessionParticipantParams{SessionID: row.ID, UserID: in.UserID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, huma.Error404NotFound("no such participant")
	}
	if err != nil {
		return nil, a.internal(ctx, "read participant", err)
	}
	if cur.Role == ParticipantOwner {
		return nil, huma.Error409Conflict("the person who started the session stays in it")
	}
	acc, err := a.sessionAccessOf(ctx, row, s.UserID)
	if err != nil {
		return nil, err
	}
	cancelsOwn := cur.State == ParticipantInvited && cur.InvitedBy == s.UserID && acc.participant
	if !acc.starter && !acc.manager && !cancelsOwn {
		return nil, huma.Error403Forbidden("only the person who started this session or a Project Manager may remove a participant")
	}
	auditID, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint audit id", err)
	}
	defer a.listingChanged(row.ProjectID, in.UserID)
	_, err = a.q.RemoveSessionParticipant(ctx, sqlc.RemoveSessionParticipantParams{
		SessionID: row.ID, UserID: in.UserID, Actor: s.UserID, AuditID: auditID, ProjectID: row.ProjectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, huma.Error404NotFound("no such participant")
	}
	if err != nil {
		return nil, a.internal(ctx, "remove participant", err)
	}
	a.log.Info("session participant removed",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.String("by", s.UserID), zap.String("user_id", in.UserID))
	return nil, nil
}

// SessionInvitation is one open invitation to a session.
type SessionInvitation struct {
	ConversationID   string      `json:"conversation_id" format:"uuid"`
	SessionID        string      `json:"session_id" format:"uuid" doc:"IMM-2662. The same value as conversation_id under its session name; the old key stays until the /conversations aliases go (IMM-2666)."`
	Organization     ActivityRef `json:"organization"`
	Project          ActivityRef `json:"project"`
	Title            string      `json:"title"`
	Status           string      `json:"status" doc:"The session's stored status."`
	InvitedBy        string      `json:"invited_by" doc:"Who invited them: a person's id."`
	InvitedAt        time.Time   `json:"invited_at"`
	ParticipantCount int         `json:"participant_count,omitempty" required:"false" doc:"IMM-2713. Absent when 0. The people in the session, as on an Activity row: invited or joined, the starter included."`
	Message          string      `json:"message" doc:"The message whose @mention invited them, cut to 500 characters; empty for an invitation made from the Participants tab."`
}

// ListSessionInvitationsOutput is the response of GET /api/v1/session-invitations.
type ListSessionInvitationsOutput struct {
	Body struct {
		Invitations []SessionInvitation `json:"invitations" nullable:"false" doc:"The caller's open invitations, newest first, at most 100."`
	}
}

// ListSessionInvitationsInput is the request of GET /api/v1/session-invitations.
type ListSessionInvitationsInput struct{}

// ListSessionInvitations is GET /api/v1/session-invitations: the sessions the
// caller is invited to and has neither joined nor dismissed, newest first.
// Any signed-in person may call it; every token (project, organization and install) is refused by the guard.
// An invitation to a project the caller can no longer read sessions in
// is left out, by the same readable set as the Activity listing.
func (a *SessionAPI) ListSessionInvitations(ctx context.Context, _ *ListSessionInvitationsInput) (*ListSessionInvitationsOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	all, orgs, projects, err := a.activityReadable(ctx, s.UserID)
	if err != nil {
		return nil, a.internal(ctx, "read invitation access", err)
	}
	if orgs == nil {
		orgs = []pgtype.UUID{}
	}
	if projects == nil {
		projects = []pgtype.UUID{}
	}
	rows, err := a.q.ListSessionInvitations(ctx, sqlc.ListSessionInvitationsParams{
		UserID: s.UserID, AllProjects: all, ReadableOrganizationIds: orgs, ReadableProjectIds: projects, RowLimit: maxInvitationList,
	})
	if err != nil {
		return nil, a.internal(ctx, "list invitations", err)
	}
	out := &ListSessionInvitationsOutput{}
	out.Body.Invitations = make([]SessionInvitation, 0, len(rows))
	for _, r := range rows {
		msg := r.Message
		if rs := []rune(msg); len(rs) > maxInvitationMessage {
			msg = string(rs[:maxInvitationMessage])
		}
		out.Body.Invitations = append(out.Body.Invitations, SessionInvitation{
			SessionID:      uuidString(r.SessionID),
			ConversationID: uuidString(r.SessionID),
			Organization:   ActivityRef{ID: uuidString(r.OrganizationID), Slug: r.OrganizationSlug, Name: r.OrganizationName},
			Project:        ActivityRef{ID: uuidString(r.ProjectID), Slug: r.ProjectSlug, Name: r.ProjectName},
			Title:          r.Title, Status: r.Status, InvitedBy: r.InvitedBy, InvitedAt: r.InvitedAt.Time, Message: msg, ParticipantCount: int(r.ParticipantCount),
		})
	}
	return out, nil
}

// mentionPlan is a message's checked mentions.
type mentionPlan struct {
	// ids are the people mentioned, once each, the sender left out.
	ids []string
}

// checkMentions validates the mentions of a message to row sent by the
// person by, before anything is sent. A token may not mention. Each id must
// be a person who is a member of the project; one who is not is a 422. The
// sender must be able to invite, since a mention of someone outside the
// session invites them. The sender's own id is dropped, and repeats.
func (a *SessionAPI) checkMentions(ctx context.Context, row sqlc.Session, mentions []string) (mentionPlan, error) {
	var plan mentionPlan
	if len(mentions) == 0 {
		return plan, nil
	}
	s, ok := SessionFromContext(ctx)
	if !ok {
		return plan, huma.Error422UnprocessableEntity("a project token cannot mention people", &huma.ErrorDetail{Location: "body.mentions", Message: "a mention invites a person into the session, which only a person can do"})
	}
	allowed, err := a.mayInvite(ctx, row, s.UserID)
	if err != nil {
		return plan, err
	}
	if !allowed {
		return plan, errNotInSession()
	}
	for i, m := range mentions {
		loc := "body.mentions"
		if !validSubject(m) {
			return plan, huma.Error422UnprocessableEntity("invalid mention", &huma.ErrorDetail{Location: loc, Message: "mentions must be people's ids: not blank, not padded and not a project token", Value: i})
		}
		if m == s.UserID || slices.Contains(plan.ids, m) {
			continue
		}
		if !a.isProjectMember(ctx, m, row.ProjectID) {
			return plan, huma.Error422UnprocessableEntity("a mentioned person is not a member of the project", &huma.ErrorDetail{Location: loc, Message: "only members of the session's project can be mentioned", Value: i})
		}
		plan.ids = append(plan.ids, m)
	}
	return plan, nil
}

// applyMentions records the mentions of message n, which the server has
// accepted, and invites each mentioned person who has no row at all. Anyone
// with a row (a participant, one already invited, or one who left or
// dismissed) is only recorded, for notification (later): a person who
// declined is not asked again by every later mention. A failure
// is logged and not returned: the message is sent and cannot be taken back,
// and recording is idempotent, so the caller can mention again.
func (a *SessionAPI) applyMentions(ctx context.Context, row sqlc.Session, n int, by string, plan mentionPlan) {
	if len(plan.ids) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if err := a.q.InsertSessionMentions(ctx, sqlc.InsertSessionMentionsParams{SessionID: row.ID, N: int32(n), UserIds: plan.ids}); err != nil {
		a.log.Warn("session: record mentions failed", zap.String("session_id", uuidString(row.ID)), zap.Int("n", n), zap.Error(err))
	}
	for _, id := range plan.ids {
		// Anyone who has a row, whatever its state, is only recorded: a
		// person who left or dismissed is not asked again by every later
		// mention. An explicit invite (InviteParticipant) still asks again.
		_, err := a.q.GetSessionParticipant(ctx, sqlc.GetSessionParticipantParams{SessionID: row.ID, UserID: id})
		if !errors.Is(err, pgx.ErrNoRows) {
			if err != nil {
				a.log.Warn("session: read a mentioned person's row failed", zap.String("session_id", uuidString(row.ID)), zap.Int("n", n), zap.Error(err))
			}
			continue
		}
		if _, err := a.invite(ctx, row, id, by, pgtype.Int4{Int32: int32(n), Valid: true}); err != nil {
			a.log.Warn("session: invite a mentioned person failed", zap.String("session_id", uuidString(row.ID)), zap.Int("n", n), zap.Error(err))
		}
	}
}

// mentionsByMessage is the stored mentions of a session by message n.
func (a *SessionAPI) mentionsByMessage(ctx context.Context, id pgtype.UUID) (map[int][]string, error) {
	rows, err := a.q.ListSessionMentions(ctx, id)
	if err != nil {
		return nil, err
	}
	out := map[int][]string{}
	for _, r := range rows {
		out[int(r.N)] = append(out[int(r.N)], r.UserID)
	}
	return out, nil
}

// participantSession is session, for a route that acts in the
// session (sends, answers, stops): the caller must also be allowed to act in
// it (requireParticipant).
func (a *SessionAPI) participantSession(ctx context.Context, projectRaw, idRaw string) (sqlc.Session, error) {
	row, err := a.session(ctx, projectRaw, idRaw)
	if err != nil {
		return row, err
	}
	return row, a.requireParticipant(ctx, row)
}

// participantProjectSession is projectSession with the same check,
// for the request routes, whose own variant is about who sent a request.
func (a *SessionAPI) participantProjectSession(ctx context.Context, projectRaw, idRaw string) (sqlc.Session, error) {
	row, err := a.projectSession(ctx, projectRaw, idRaw)
	if err != nil {
		return row, err
	}
	return row, a.requireParticipant(ctx, row)
}

// ProjectMember is one person who can be invited to the project's sessions.
type ProjectMember struct {
	UserID string `json:"user_id" doc:"The person's id, an OIDC subject: resolve it to a name with GET /api/v1/users."`
}

// ProjectMembersInput names a project.
type ProjectMembersInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// ProjectMembersOutput is the response of GET /api/v1/projects/{projectID}/members.
type ProjectMembersOutput struct {
	Body struct {
		Members []ProjectMember `json:"members" nullable:"false" doc:"The people who can read the project's conversations, by id, at most 200 (the limit of GET /api/v1/users). No name and no email: resolve ids with GET /api/v1/users."`
	}
}

// maxProjectMembers is how many members the route answers: what one
// GET /api/v1/users takes, so the picker can name every one in one call.
const maxProjectMembers = MaxUserLookup

// ListProjectMembers is GET /api/v1/projects/{projectID}/members: the people
// a session of the project can invite or @mention (IMM-2607, IMM-2608). A
// member is a person who can read the project's sessions, the same test
// the invite route applies, so everyone listed can be invited and no one
// else. It needs AgentConversations: Read and a signed-in person; a project
// token is refused (a token is never invited).
func (a *SessionAPI) ListProjectMembers(ctx context.Context, in *ProjectMembersInput) (*ProjectMembersOutput, error) {
	p, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	if _, viaToken := TokenFromContext(ctx); viaToken {
		return nil, huma.Error403Forbidden("a project token cannot list the project's members")
	}
	if _, ok := actorFromContext(ctx); !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	lister, ok := a.activity.Authorizer.(SubjectLister)
	if !ok {
		return nil, a.internal(ctx, "list members", errors.New("the authorizer cannot list subjects"))
	}
	scope := db.Scope{Project: uuidString(p.ID), Organization: organizationDomainOf(uuidString(p.OrganizationID))}
	subs, err := lister.SubjectsIn(scope)
	if err != nil {
		return nil, a.internal(ctx, "list members", err)
	}
	out := &ProjectMembersOutput{}
	out.Body.Members = []ProjectMember{}
	for _, sub := range subs {
		if !validSubject(sub) || !a.isProjectMember(ctx, sub, p.ID) {
			continue
		}
		if len(out.Body.Members) == maxProjectMembers {
			break
		}
		out.Body.Members = append(out.Body.Members, ProjectMember{UserID: sub})
	}
	return out, nil
}
