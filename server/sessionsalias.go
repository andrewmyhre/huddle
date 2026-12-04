package server

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"
)

// The /sessions routes (IMM-2661, part of IMM-2199).
//
// Every /conversations route under a project is also served at /sessions,
// with `sessionID` for the path parameter and session names in the JSON
// (`session`, `sessions`, `undelivered_sessions`, and on the state stream
// `event: session`). The old paths answer what they always did, byte for
// byte, and the OpenAPI document marks them deprecated. One handler serves
// both: the /sessions route's input and output types are copies of the old
// ones that differ only in the tags (sessionsalias_types.go), so a value of
// one converts to the other and the handler never learns which family it
// served. TestSessionsRouteTypesCopyTheirOld pins "differ only in the
// tags", and TestConversationRoutesAreUnchanged pins the old shape.
//
// Not aliased, because they are not under /conversations and so have no
// /sessions twin to name: GET /activity (parent_conversation_id), GET
// /requests (conversation_id), GET /session-invitations (conversation_id)
// and DELETE .../permission-rules/{ruleID} (stopped_conversations). Since
// IMM-2662 each sends its session key next to the old one (parent_session_id,
// session_id, stopped_sessions), and /requests takes a session_id query
// parameter next to conversation_id; IMM-2666 removes the old keys.

const (
	// SessionsPath lists a project's sessions, or starts one: the
	// ConversationsPath of the /sessions family.
	SessionsPath = ProjectPath + "/sessions"
	// SessionPath reads one session.
	SessionPath = SessionsPath + "/{sessionID}"
)

// SessionsPathOf is the /sessions path of a /conversations path.
func SessionsPathOf(sessionPath string) string {
	return strings.NewReplacer("/conversations", "/sessions", "{conversationID}", "{sessionID}").Replace(sessionPath)
}

// operationDeprecated records the operation ids whose OpenAPI entry is marked
// deprecated (specpatch.go).
var operationDeprecated sync.Map // operation id -> true

// convertTo copies from into a To. It panics when From does not convert to
// To; sessionTypesConvert checks every pair at registration, so a request
// never reaches the panic.
func convertTo[To, From any](from *From) *To {
	to := reflect.New(reflect.TypeOf((*To)(nil)).Elem())
	to.Elem().Set(reflect.ValueOf(from).Elem().Convert(to.Elem().Type()))
	return to.Interface().(*To)
}

// convertible reports whether a From converts to a To.
func convertible[From, To any]() bool {
	return reflect.TypeOf((*From)(nil)).Elem().ConvertibleTo(reflect.TypeOf((*To)(nil)).Elem())
}

// sessionIn serves a /sessions route with the handler of its /conversations
// route, which takes Old, from the same fields in N.
func sessionIn[N, Old, O any](h func(context.Context, *Old) (*O, error)) func(context.Context, *N) (*O, error) {
	return func(ctx context.Context, in *N) (*O, error) {
		return h(ctx, convertTo[Old](in))
	}
}

// sessionInOut is sessionIn for a route whose output has a session-named
// copy O2 too.
func sessionInOut[N, O2, Old, O any](h func(context.Context, *Old) (*O, error)) func(context.Context, *N) (*O2, error) {
	return func(ctx context.Context, in *N) (*O2, error) {
		out, err := h(ctx, convertTo[Old](in))
		if err != nil || out == nil {
			return nil, err
		}
		return convertTo[O2](out), nil
	}
}

// sessionOut is sessionIn for a route whose input is the same type in both
// families (it has no id in its path) and whose output has a copy O2.
func sessionOut[O2, I, O any](h func(context.Context, *I) (*O, error)) func(context.Context, *I) (*O2, error) {
	return func(ctx context.Context, in *I) (*O2, error) {
		out, err := h(ctx, in)
		if err != nil || out == nil {
			return nil, err
		}
		return convertTo[O2](out), nil
	}
}

// sessionAlias is how one /conversations route is served at /sessions.
type sessionAlias struct {
	id       string // the operation id of the /sessions route
	register func(r *Router, a *SessionAPI, op Operation) error
}

// sessionAliases is every route under ConversationsPath, by "METHOD path".
// RegisterSessionAliases refuses a route under ConversationsPath that is not
// listed, so a new session route cannot ship without its twin.
var sessionAliases = map[string]sessionAlias{
	"POST " + ConversationsPath: {"create-session", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionOut[SessionsRouteConversationCreatedOutput](a.Create))
	}},
	"GET " + ConversationsPath: {"list-sessions", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionOut[SessionsRouteListConversationsOutput](a.List))
	}},
	"DELETE " + ConversationsPath: {"delete-sessions", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, a.DeleteMany)
	}},
	"GET " + ConversationPath: {"get-session", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionInOut[SessionsRouteGetSessionInput, SessionsRouteConversationOutput](a.Get))
	}},
	"PATCH " + ConversationPath: {"rename-session", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionInOut[SessionsRouteRenameConversationInput, SessionsRouteRenameConversationOutput](a.Rename))
	}},
	"DELETE " + ConversationPath: {"delete-session", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteSessionInput](a.Delete))
	}},
	"POST " + ConversationMessagesPath: {"send-session-message", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteSendConversationMessageInput](a.SendMessage))
	}},
	"GET " + ConversationParticipantsPath: {"list-session-participants", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteSessionParticipantsInput](a.ListParticipants))
	}},
	"POST " + ConversationParticipantsPath: {"invite-session-participant", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteInviteParticipantInput](a.InviteParticipant))
	}},
	"POST " + ConversationParticipantJoinPath: {"join-session", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteSessionParticipantsInput](a.JoinSession))
	}},
	"POST " + ConversationParticipantDismissPath: {"dismiss-session-invitation", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteSessionParticipantsInput](a.DismissInvitation))
	}},
	"POST " + ConversationParticipantLeavePath: {"leave-session", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteSessionParticipantsInput](a.LeaveSession))
	}},
	"DELETE " + ConversationParticipantPath: {"remove-session-participant", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteRemoveParticipantInput](a.RemoveParticipant))
	}},
	"GET " + ConversationEventsPath: {"list-session-events", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteListSessionEventsInput](a.Events))
	}},
	"PUT " + ConversationReadPath: {"mark-session-read", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteMarkConversationReadInput](a.MarkRead))
	}},
	"GET " + ConversationEventsStreamPath: {"stream-session-events", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, a.streamSessionEvents)
	}},
	"POST " + ConversationCancelTurnPath: {"cancel-session-turn", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteCancelTurnInput](a.CancelTurn))
	}},
	"POST " + ConversationAgentDismissPath: {"dismiss-session-agent", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteDismissAgentInput](a.DismissAgent))
	}},
	"POST " + ConversationCompactPath: {"compact-session", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteCompactSessionInput](a.Compact))
	}},
	"POST " + ConversationStopPath: {"stop-session", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionInOut[SessionsRouteSessionInput, SessionsRouteConversationOutput](a.Stop))
	}},
	"POST " + ConversationResumePath: {"resume-session", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionInOut[SessionsRouteSessionInput, SessionsRouteConversationOutput](a.Resume))
	}},
	"POST " + ConversationRestartPath: {"restart-session", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionInOut[SessionsRouteSessionInput, SessionsRouteConversationOutput](a.Restart))
	}},
	"PUT " + ConversationModelPath: {"change-session-model", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionInOut[SessionsRouteChangeModelInput, SessionsRouteConversationOutput](a.ChangeModel))
	}},
	"PUT " + ConversationImagePath: {"change-session-image", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionInOut[SessionsRouteChangeImageInput, SessionsRouteConversationOutput](a.ChangeImage))
	}},
	"GET " + ConversationGoalPath: {"get-session-goal", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteSessionGoalInput](a.GetGoal))
	}},
	"PUT " + ConversationGoalPath: {"set-session-goal", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteSetSessionGoalInput](a.SetGoal))
	}},
	"DELETE " + ConversationGoalPath: {"clear-session-goal", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteSessionGoalInput](a.ClearGoal))
	}},
	"POST " + ConversationGoalProposalApprovePath: {"approve-session-goal-proposal", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteGoalProposalDecisionInput](a.ApproveGoalProposal))
	}},
	"POST " + ConversationGoalProposalRejectPath: {"reject-session-goal-proposal", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteGoalProposalDecisionInput](a.RejectGoalProposal))
	}},
	"PUT " + ConversationSubscriptionSharePath: {"share-session-subscription", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionInOut[SessionsRouteSessionInput, SessionsRouteSubscriptionShareOutput](a.ShareSubscription))
	}},
	"DELETE " + ConversationSubscriptionSharePath: {"unshare-session-subscription", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionInOut[SessionsRouteSessionInput, SessionsRouteSubscriptionShareOutput](a.UnshareSubscription))
	}},
	"POST " + ConversationDismissPath: {"dismiss-session", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionInOut[SessionsRouteSessionInput, SessionsRouteConversationOutput](a.Dismiss))
	}},
	"POST " + ConversationMessageProcessNextPath: {"process-next-session-message", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteProcessNextInput](a.ProcessNext))
	}},
	"POST " + ConversationMessageCancelPath: {"cancel-session-message", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteProcessNextInput](a.CancelQueued))
	}},
	"POST " + ConversationMessageSendNowPath: {"send-now-session-message", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteProcessNextInput](a.SendNow))
	}},
	"POST " + ConversationMessageRedirectPath: {"redirect-session-message", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteRedirectInput](a.Redirect))
	}},
	"POST " + ConversationPermissionPath: {"answer-session-permission-prompt", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteAnswerPermissionInput](a.AnswerPermission))
	}},
	"POST " + ConversationAlwaysAllowPath: {"always-allow-session-permission-prompt", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionInOut[SessionsRouteAlwaysAllowInput, SessionsRouteAlwaysAllowOutput](a.AlwaysAllow))
	}},
	"PUT " + ConversationPermissionModePath: {"set-session-permission-mode", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteSessionPermissionModeInput](a.SetSessionPermissionMode))
	}},
	"POST " + ConversationQuestionPath: {"answer-session-agent-question", func(r *Router, a *SessionAPI, op Operation) error {
		return Register(r, op, sessionIn[SessionsRouteAnswerQuestionInput](a.AnswerQuestion))
	}},
}

// streamSessionEvents is StreamEvents for the /sessions route: the same
// stream, with its state frame named session.
func (a *SessionAPI) streamSessionEvents(ctx context.Context, in *SessionsRouteStreamSessionEventsInput) (*huma.StreamResponse, error) {
	return a.streamEvents(ctx, convertTo[StreamSessionEventsInput](in), true)
}

// reauthSessionEvents is reauthEvents for the /sessions stream's route.
func (a *SessionAPI) reauthSessionEvents(ctx context.Context, in *SessionsRouteStreamSessionEventsInput) (*huma.StreamResponse, error) {
	return a.reauthEvents(ctx, convertTo[StreamSessionEventsInput](in))
}

// sessionTypesConvert is every pair a /sessions route converts between.
// RegisterSessionAliases fails when one no longer converts, which only a
// change to the shape of a field (not a tag) can cause.
func sessionTypesConvert() error {
	return checkConvertPairs([]convertPair{
		{"AlwaysAllowInput", convertible[SessionsRouteAlwaysAllowInput, AlwaysAllowInput]()},
		{"AnswerPermissionInput", convertible[SessionsRouteAnswerPermissionInput, AnswerPermissionInput]()},
		{"AnswerQuestionInput", convertible[SessionsRouteAnswerQuestionInput, AnswerQuestionInput]()},
		{"CancelTurnInput", convertible[SessionsRouteCancelTurnInput, CancelTurnInput]()},
		{"ChangeModelInput", convertible[SessionsRouteChangeModelInput, ChangeModelInput]()},
		{"ChangeImageInput", convertible[SessionsRouteChangeImageInput, ChangeImageInput]()},
		{"CompactSessionInput", convertible[SessionsRouteCompactSessionInput, CompactSessionInput]()},
		{"SessionInput", convertible[SessionsRouteSessionInput, SessionInput]()},
		{"SessionGoalInput", convertible[SessionsRouteSessionGoalInput, SessionGoalInput]()},
		{"GoalProposalDecisionInput", convertible[SessionsRouteGoalProposalDecisionInput, GoalProposalDecisionInput]()},
		{"SetSessionGoalInput", convertible[SessionsRouteSetSessionGoalInput, SetSessionGoalInput]()},
		{"SessionParticipantsInput", convertible[SessionsRouteSessionParticipantsInput, SessionParticipantsInput]()},
		{"SessionPermissionModeInput", convertible[SessionsRouteSessionPermissionModeInput, SessionPermissionModeInput]()},
		{"DismissAgentInput", convertible[SessionsRouteDismissAgentInput, DismissAgentInput]()},
		{"GetSessionInput", convertible[SessionsRouteGetSessionInput, GetSessionInput]()},
		{"InviteParticipantInput", convertible[SessionsRouteInviteParticipantInput, InviteParticipantInput]()},
		{"ListSessionEventsInput", convertible[SessionsRouteListSessionEventsInput, ListSessionEventsInput]()},
		{"MarkConversationReadInput", convertible[SessionsRouteMarkConversationReadInput, MarkConversationReadInput]()},
		{"ProcessNextInput", convertible[SessionsRouteProcessNextInput, ProcessNextInput]()},
		{"RedirectInput", convertible[SessionsRouteRedirectInput, RedirectInput]()},
		{"RemoveParticipantInput", convertible[SessionsRouteRemoveParticipantInput, RemoveParticipantInput]()},
		{"RenameConversationInput", convertible[SessionsRouteRenameConversationInput, RenameConversationInput]()},
		{"SendConversationMessageInput", convertible[SessionsRouteSendConversationMessageInput, SendConversationMessageInput]()},
		{"StreamSessionEventsInput", convertible[SessionsRouteStreamSessionEventsInput, StreamSessionEventsInput]()},
		{"ConversationCreatedOutput", convertible[ConversationCreatedOutput, SessionsRouteConversationCreatedOutput]()},
		{"ListConversationsOutput", convertible[ListConversationsOutput, SessionsRouteListConversationsOutput]()},
		{"ConversationOutput", convertible[ConversationOutput, SessionsRouteConversationOutput]()},
		{"RenameConversationOutput", convertible[RenameConversationOutput, SessionsRouteRenameConversationOutput]()},
		{"AlwaysAllowOutput", convertible[AlwaysAllowOutput, SessionsRouteAlwaysAllowOutput]()},
	})
}

// convertPair is a type pair and whether it converts.
type convertPair struct {
	name string
	ok   bool
}

// checkConvertPairs fails on the first pair that does not convert.
func checkConvertPairs(pairs []convertPair) error {
	for _, p := range pairs {
		if !p.ok {
			return fmt.Errorf("the /sessions copy of %s no longer converts to or from it: it differs in more than tags", p.name)
		}
	}
	return nil
}

// RegisterSessionAliases serves every route registered under ConversationsPath
// on r at the matching /sessions path too (IMM-2661), with the old route's
// method, permission and status, and marks the old ones deprecated in the
// OpenAPI document. It is called once, after the /conversations routes are
// registered. A route under ConversationsPath with no entry in sessionAliases
// is an error, so a new one cannot ship without its twin.
func (a *SessionAPI) RegisterSessionAliases(r *Router) error {
	if err := sessionTypesConvert(); err != nil {
		return err
	}
	olds := append([]Operation(nil), r.registered...)
	renamer := strings.NewReplacer("conversations", "sessions", "conversation", "session", "Conversations", "Sessions", "Conversation", "Session")
	for _, old := range olds {
		if old.Path != ConversationsPath && !strings.HasPrefix(old.Path, ConversationsPath+"/") {
			continue
		}
		e, ok := sessionAliases[old.Method+" "+old.Path]
		if !ok {
			return fmt.Errorf("route %s %s (%s) has no /sessions alias: add it to sessionAliases", old.Method, old.Path, old.OperationID)
		}
		op := old
		op.OperationID = e.id
		op.Path = SessionsPathOf(old.Path)
		op.Summary = renamer.Replace(old.Summary)
		op.Description = fmt.Sprintf("The /sessions form of %s, which is deprecated: the same route and permission, with session where its JSON says conversation (sessionID in the path; session, sessions and undelivered_sessions in the body; `event: session` on the state stream). %s", old.OperationID, old.Description)
		if e.id == "stream-session-events" {
			// The state frame is named session on this family.
			op.Description = strings.NewReplacer("`conversation` ({conversation, view}", "`session` ({session, view}").Replace(op.Description)
		}
		op.Tags = make([]string, len(old.Tags))
		for i, t := range old.Tags {
			op.Tags[i] = renamer.Replace(t)
		}
		if err := e.register(r, a, op); err != nil {
			return fmt.Errorf("register %s: %w", e.id, err)
		}
		operationDeprecated.Store(old.OperationID, true)
	}
	return nil
}
