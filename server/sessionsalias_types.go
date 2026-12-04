package server

import (
	"encoding/json"
	"time"
)

// The inputs of the /sessions routes (IMM-2661). Each is the input of the
// /conversations route it aliases, field for field and tag for tag, except the
// path parameter: it is named sessionID. The Go field is SessionID in both, so
// a value of the type converts to the old one (sessionsalias.go), which is how
// one handler serves both families (IMM-2664 renamed the old types' field).

// SessionsRouteAlwaysAllowInput is AlwaysAllowInput for the /sessions family.
type SessionsRouteAlwaysAllowInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	RequestID string `path:"requestID" minLength:"1" maxLength:"200" doc:"The request id, from the live view's permission_requests."`
	Body      struct {
		SuggestionID string `json:"suggestion_id,omitempty" maxLength:"200" doc:"The request's suggestion to store, by id, from its always_allow options. Empty stores the rule built from the call (the option whose suggestion_id is empty). No other rule can be sent: the rule is the server's, not the client's."`
	}
}

// SessionsRouteAnswerPermissionInput is AnswerPermissionInput for the /sessions family.
type SessionsRouteAnswerPermissionInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	RequestID string `path:"requestID" minLength:"1" maxLength:"200" doc:"The request id, from the live view's permission_requests or a permission_requested event."`
	Body      struct {
		Allow         bool     `json:"allow" doc:"true runs the tool call; false denies it."`
		Message       string   `json:"message,omitempty" maxLength:"2000" doc:"On a deny, the reason the agent is given, verbatim; it is not redacted, so do not put secrets in it. Empty gives a standard reason."`
		SuggestionIDs []string `json:"suggestion_ids,omitempty" maxItems:"16" doc:"With an allow, the request's suggestions to apply for the rest of the session, by id; ignored with a deny."`
	}
}

// SessionsRouteAnswerQuestionInput is AnswerQuestionInput for the /sessions family.
type SessionsRouteAnswerQuestionInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	RequestID string `path:"requestID" minLength:"1" maxLength:"200" doc:"The question's request id, from the live view's question_requests or a question_asked event."`
	Body      struct {
		Answers []QuestionReplyBody `json:"answers" nullable:"false" minItems:"1" maxItems:"16" doc:"One answer per question asked, in the order asked."`
	}
}

// SessionsRouteCancelTurnInput is CancelTurnInput for the /sessions family.
type SessionsRouteCancelTurnInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	TurnID    string `query:"turn_id" required:"false" maxLength:"200" doc:"Cancel only if this is the turn running (a message's turn_id), so a repeated press cannot cancel the turn that started after it: 409 otherwise. Omit to cancel whichever turn is running."`
}

// SessionsRouteCompactSessionInput is CompactSessionInput for the /sessions family.
type SessionsRouteCompactSessionInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
}

// SessionsRouteSessionInput is SessionInput for the /sessions family.
type SessionsRouteSessionInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
}

// SessionsRouteSessionParticipantsInput is SessionParticipantsInput for the /sessions family.
type SessionsRouteSessionParticipantsInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
}

// SessionsRouteSessionPermissionModeInput is SessionPermissionModeInput for the /sessions family.
type SessionsRouteSessionPermissionModeInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	Body      SetPermissionModeBody
}

// SessionsRouteDismissAgentInput is DismissAgentInput for the /sessions family.
type SessionsRouteDismissAgentInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	AgentID   string `path:"agentID" maxLength:"200" doc:"The agent's id, as the live view names it."`
}

// SessionsRouteGetSessionInput is GetSessionInput for the /sessions family.
type SessionsRouteGetSessionInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	// IMM-2456.
	Since string `query:"since" required:"false" maxLength:"255" doc:"A message's prompt_id (as SendMessage returns it): only the messages from that one on, in order, are returned, so a poll for one turn's reply does not read the whole history. Every other field is as without it. A prompt_id that names no message of this session (another session's, say) is 422, never an empty list. Omit for every message. A server older than this parameter ignores it and returns every message."`
}

// SessionsRouteInviteParticipantInput is InviteParticipantInput for the /sessions family.
type SessionsRouteInviteParticipantInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	Body      struct {
		UserID string `json:"user_id" minLength:"1" maxLength:"255" doc:"The person to invite: a member of the session's project (they can read its conversations)."`
	}
}

// SessionsRouteListSessionEventsInput is ListSessionEventsInput for the /sessions family.
type SessionsRouteListSessionEventsInput struct {
	ProjectID     string `path:"projectID" doc:"The project's id or its slug."`
	SessionID     string `path:"sessionID" format:"uuid" doc:"Session id."`
	AfterSeq      int64  `query:"after_seq" default:"0" minimum:"0" doc:"Return the events after this seq; 0 for the first page."`
	Limit         int32  `query:"limit" default:"500" minimum:"1" maximum:"1000"`
	BeforeSeq     int64  `query:"before_seq" default:"0" minimum:"0" doc:"IMM-2585: return the stretch of history before this seq instead of the page after after_seq: the events within window_seconds of the newest event before this seq (at most limit of them), oldest first. An idle gap is skipped, since the stretch is measured from the newest event stored before this seq. Heartbeat events are not history (IMM-2830): they are neither returned nor counted for the anchor or has_older, so a session left running for hours still opens on its last messages. Needs window_seconds; not with after_seq. 0 for the forward page."`
	WindowSeconds int32  `query:"window_seconds" default:"0" minimum:"0" maximum:"604800" doc:"With before_seq: the length of the stretch, in seconds."`
}

// SessionsRouteMarkConversationReadInput is MarkConversationReadInput for the /sessions family.
type SessionsRouteMarkConversationReadInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	Body      struct {
		Seq int64 `json:"seq" minimum:"0" doc:"The highest event seq the person has seen: the seq of the last event the page shows (GET .../events, or the stream's id). Only ever moves the marker forward, so a smaller seq than the stored one changes nothing, and it is capped at the conversation's last stored event."`
	}
}

// SessionsRouteProcessNextInput is ProcessNextInput for the /sessions family.
type SessionsRouteProcessNextInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	N         int    `path:"n" minimum:"1" doc:"The message's number in the conversation (ConversationMessage.n)."`
}

// SessionsRouteRedirectInput is RedirectInput for the /sessions family.
type SessionsRouteRedirectInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	N         int    `path:"n" minimum:"1" doc:"The message's number in the conversation (ConversationMessage.n)."`
	Body      struct {
		ProviderID string `json:"provider_id,omitempty" required:"false" doc:"The provider to move the conversation to, by id or name. Needs model too: a model on one provider says nothing about another."`
		Model      string `json:"model,omitempty" required:"false" doc:"The model to move the conversation to. Alone: the conversation's own provider with that model."`
	}
}

// SessionsRouteRemoveParticipantInput is RemoveParticipantInput for the /sessions family.
type SessionsRouteRemoveParticipantInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	UserID    string `path:"userID" doc:"The person's id, as GET .../participants returns it."`
}

// SessionsRouteChangeModelInput is ChangeModelInput for the /sessions family.
type SessionsRouteChangeModelInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	Body      struct {
		ProviderID     string `json:"provider_id,omitempty" required:"false" doc:"The provider to run the conversation on, by id or name. Needs model too: a model on one provider says nothing about another."`
		Model          string `json:"model,omitempty" required:"false" doc:"The model to run the conversation on. Alone: the conversation's own provider with that model. With subscription_id: one of the subscription's models (GET .../providers lists them)."`
		SubscriptionID string `json:"subscription_id,omitempty" required:"false" format:"uuid" doc:"Switch the conversation onto one of your own Claude subscriptions (IMM-2968), with model and no provider_id. Only the conversation's owner, only while it is idle (409 otherwise), only an active subscription of theirs (404 for another's, 409 when it is not signed in), and 409 when the project only allows providers that are not Anthropic's. The conversation keeps its history and is a conversation on a subscription from then on: it cannot be switched back to a provider."`
	}
}

// SessionsRouteChangeImageInput is ChangeImageInput for the /sessions family.
type SessionsRouteChangeImageInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	Body      struct {
		ImageID string `json:"image_id" minLength:"1" maxLength:"64" doc:"The catalog image to run the conversation on: one the project allows (GET .../images lists them)."`
	}
}

// SessionsRouteRenameConversationInput is RenameConversationInput for the /sessions family.
type SessionsRouteRenameConversationInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	Body      struct {
		Title string `json:"title" maxLength:"1000" doc:"The new title: trimmed, then 1 to 200 characters with no newline or other control character (422 otherwise)."`
	}
}

// SessionsRouteSendConversationMessageInput is SendConversationMessageInput for the /sessions family.
type SessionsRouteSendConversationMessageInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	Body      struct {
		Message string `json:"message" minLength:"1" maxLength:"100000"`
		// IMM-2606.
		Mentions []string `json:"mentions,omitempty" required:"false" nullable:"false" maxItems:"20" doc:"The people the message @mentions (IMM-2606): their ids, as GET .../participants returns them, at most 20. Each must be a member of the project (a project token cannot mention: 422), and the sender must be a participant or a Project Manager. Once the message is accepted, each mentioned person who has no row in the session is invited (one who left or dismissed is only recorded, not asked again; an explicit invite asks again), with this message shown on their invitation; a participant is recorded as mentioned, for a notification. A mention of the sender is ignored. The message answers them back as mentions, and so does the session."`
		// IMM-2218.
		IdempotencyKey string `json:"idempotency_key,omitempty" required:"false" minLength:"1" maxLength:"255" pattern:"^[!-~]+$" doc:"Optional (IMM-2218). 1 to 255 printable ASCII characters, no space (so no NUL or control character). Kept for 7 days, then a new key. Unique in the session: a repeat of this message with the key answers the first one's message as it is now, with replayed true, and sends nothing, whatever the session's status. The same key with a different request (sender, message, output_schema, temperature, fresh, attachments) is 422; an attachment counts by its URL without the query string, its media_type and its name, so a re-signed URL replays. A repeat that reaches a server while the session is in flight on another is the usual 409 (try again shortly)."`
		// OutputSchema asks for a structured reply to the message.
		OutputSchema json.RawMessage `json:"output_schema,omitempty" required:"false" doc:"A JSON Schema object the reply must match (IMM-2191). Absent or null: an unstructured message, as before. At most 64 KiB and 32 levels deep, and it must compile as JSON Schema (draft 2020-12 unless its $schema names another draft); it may refer only to itself (no remote or file $ref); each regular expression (pattern values and patternProperties keys, at most 32 of at most 256 bytes) must be in the syntax RE2 and ECMA-262 share, with the same meaning in both (so the dot and the space classes are refused); and in a schema with one, a $ref may not reach into oneOf, if, then, else, not, patternProperties, additionalProperties or unevaluatedProperties. Otherwise the answer is 422. The turn's value is the message's structured_output, and on the turn_completed event."`
		// Temperature is the turn's sampling temperature (IMM-2219).
		Temperature *float64 `json:"temperature,omitempty" required:"false" minimum:"0" maximum:"2" doc:"The sampling temperature for this message's turn (IMM-2219): the turn's main model calls are made with it (other calls, such as a title, are not promised it). Absent: the provider's default, as before. 0 to 2 on ollama and openai_compatible. Refused on an anthropic_api_key provider, whose Claude models take no temperature (use output_schema for repeatable answers). Out of range, on Anthropic, or on a harness that cannot honour it, is 422 naming body.temperature. A per-turn sampling hint only: Huddle still chooses the model."`
		// Fresh runs the message's turn with none of the earlier turns (IMM-2221).
		Fresh bool `json:"fresh,omitempty" required:"false" doc:"Run this message's turn with none of the session's earlier turns (IMM-2221): the agent sees only this message and the session's own setup (system prompt, tools, model), as in a new session, while the session and its harness stay up. It is a side turn: the next message that is not fresh continues the session as it stood before, without this message or its reply, and every fresh message is fresh on its own. A fresh message is never folded into a running turn: it waits for the turn before it to finish, and so does the next message that is not fresh. It works with output_schema and in an unattended session. Absent or false: the turn continues the session, as before. A harness that does not support fresh turns stops the session before the message is sent rather than run it with the history."`
		// Attachments are the message's attachments, by reference (IMM-2220).
		Attachments []AttachmentInput `json:"attachments,omitempty" required:"false" nullable:"false" doc:"Files for this message, of any type, by URL (IMM-2220): at most 20, each fetched once, when the message is accepted, from an origin the server allows (HUDDLE_ATTACHMENT_ORIGINS), each at most 20 MiB and all of them at most 32 MiB. The server sniffs each one's type: an image (PNG, JPEG, WebP, GIF) or a PDF of at most 3750000 bytes goes to the model as a content block after the text when the provider's inline_attachments is true; every other attachment is written as a file into the session's working directory, at attachments/<prompt_id>/<sanitised name>, and named in a note appended to the message. A URL on an origin not allowed, too many, too large, a bad name or a media_type that disagrees with image or PDF bytes is 422, and nothing on an origin not allowed is ever fetched; a host that cannot be reached or answers 5xx is 502. A message with attachments is never folded into a running turn: it waits for its own. A URL's query string is never stored, logged or shown."`
	}
}

// SessionsRouteStreamSessionEventsInput is StreamSessionEventsInput for the /sessions family.
type SessionsRouteStreamSessionEventsInput struct {
	ProjectID   string `path:"projectID" doc:"The project's id or its slug."`
	SessionID   string `path:"sessionID" format:"uuid" doc:"Session id."`
	AfterSeq    int64  `query:"after_seq" default:"0" minimum:"0" doc:"Stream the events after this seq; 0 for all of them."`
	State       bool   `query:"state" default:"false" doc:"Also send the typed state events (IMM-2648): conversation, messages and queue, each when its content changes, and once on connect."`
	Delta       bool   `query:"delta" default:"false" doc:"With state=true: send the messages event in full once on connect, then as deltas (IMM-2658): only the messages that changed, each as GET returns it, with a version v. See docs/sessions.md, Message deltas. Without it every messages event carries every message."`
	LastEventID string `header:"Last-Event-ID" doc:"The id (seq) of the last event a reconnecting EventSource received. It takes precedence over after_seq."`
}

// The outputs of the /sessions routes whose JSON names a session
// (IMM-2661): the old output, tag for tag, with that one key named session.
// The Go field names are the old ones, so the old output converts to it.

// SessionsRouteConversationCreatedOutput is ConversationCreatedOutput for the /sessions family.
type SessionsRouteConversationCreatedOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Conversation Conversation `json:"session" doc:"Running; the first message is sent once the harness says Hello."`
		// IMM-2198.
		Message ConversationMessage `json:"message" doc:"The first message as stored, n 1, with the prompt_id its turn will carry; queued until the harness says Hello. Poll the session or its events for the turn."`
		// IMM-2218.
		Replayed bool `json:"replayed,omitempty" required:"false" doc:"Absent unless true: the request repeated an earlier create's idempotency_key, so this is that create's session and first message as they are now, and nothing was started."`
	}
}

// SessionsRouteListConversationsOutput is ListConversationsOutput for the /sessions family.
type SessionsRouteListConversationsOutput struct {
	Body struct {
		Sessions   []Conversation `json:"sessions" nullable:"false" doc:"Newest first, by updated_at."`
		NextCursor *string        `json:"next_cursor,omitempty" doc:"Present when more rows follow: pass it as cursor to get the next page. Absent on the last page."`
	}
}

// SessionsRouteConversationOutput is ConversationOutput for the /sessions family.
type SessionsRouteConversationOutput struct {
	Body struct {
		Conversation Conversation          `json:"session"`
		Messages     []ConversationMessage `json:"messages" nullable:"false" doc:"Every message sent, in order, with its turn id; with since, only those from that message on."`
		View         *LabView              `json:"view" doc:"The live agent tree while the session is in flight on this server; null otherwise."`
	}
}

// SessionsRouteRenameConversationOutput is RenameConversationOutput for the /sessions family.
type SessionsRouteRenameConversationOutput struct {
	Body struct {
		Conversation Conversation `json:"session" doc:"The conversation with its new title."`
	}
}

// SessionsRouteSubscriptionShareOutput is SubscriptionShareOutput for the /sessions family.
type SessionsRouteSubscriptionShareOutput struct{ Body SubscriptionShare }

// SessionsRouteAlwaysAllowOutput is AlwaysAllowOutput for the /sessions family.
type SessionsRouteAlwaysAllowOutput struct {
	Body struct {
		RequestID                string                  `json:"request_id"`
		Rule                     ProjectPermissionRule   `json:"rule" doc:"The rule stored. A rule the project already had is returned as it was. For a compound call's option (IMM-2580) the first of rules."`
		Rules                    []ProjectPermissionRule `json:"rules,omitempty" nullable:"false" doc:"Every rule stored, set only when the chosen option stored several (a compound Bash call)."`
		UndeliveredConversations []string                `json:"undelivered_sessions" nullable:"false" doc:"Running conversations of the project that did not take the new list (the send was retried and failed). They keep asking about calls the rule covers until they reconnect or the rules change again."`
	}
}

// SessionsRouteSessionGoalInput is SessionGoalInput for the /sessions family.
type SessionsRouteSessionGoalInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
}

// SessionsRouteGoalProposalDecisionInput is GoalProposalDecisionInput for the /sessions family.
type SessionsRouteGoalProposalDecisionInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	Body      struct {
		ProposedAt time.Time `json:"proposed_at" doc:"The proposed_at of the proposal the person was shown (GET .../goal). A proposal replaced since is not decided by mistake: 409."`
	}
}

// SessionsRouteSetSessionGoalInput is SetSessionGoalInput for the /sessions family.
type SessionsRouteSetSessionGoalInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"sessionID" format:"uuid" doc:"Session id."`
	Body      GoalInput
}
