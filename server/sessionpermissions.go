package server

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/hub"
)

// Permission prompts (IMM-2011). A session's harness runs with
// AskPermissionEnv set, so a tool call outside the harness's own allowlist
// is held for a person's decision: the harness sends PermissionRequested,
// the live view lists it (LabAgent.PermissionRequests) and the session
// log stores it. A person with PermissionPrompts: Answer in the project
// answers it through AnswerPermission, which forwards a PermissionDecision
// to the harness through the hub; the harness's PermissionResolved, also
// stored, is the record of how it ended.
//
// decidePermission is the one place a decision is made, by a person here
// and by the server-side timeout (IMM-2012, heldcalls.go, answered_by
// TIMEOUT), so both go through the same checks and the same audit, and the
// hub lets exactly one of them win.

// AskPermissionEnv is the harness env that turns permission prompts on: the
// Claude harness holds a gated tool call for a decision instead of denying
// it (harnesses/claude/src/runner.ts, ASK_PERMISSION_ENV). Every
// session launch sets it; a launch without it keeps denying
// tools outside the allowlist, since nobody is there to answer.
const AskPermissionEnv = "HUDDLE_ASK_PERMISSION"

// permissionResponder is a LabSession that takes permission decisions: the
// hub's Session.
type permissionResponder interface {
	RespondPermission(ctx context.Context, decision *harnessv1.PermissionDecision) error
}

// Errors of decidePermission.
var (
	// errPermissionNotPending: no agent of the session holds the
	// request, it was answered already, its agent is LOST or terminal, or
	// the harness has ended (hub.ErrNotPending).
	errPermissionNotPending = errors.New("the permission request is not pending: it was answered already, or its agent has ended or lost contact")
	// errPermissionsUnsupported: the harness takes no decisions.
	errPermissionsUnsupported = errors.New("this conversation's harness does not take permission decisions")
	// errPermissionNoHarness: there is no harness to send the decision to.
	errPermissionNoHarness = errors.New("the conversation's harness is not connected")
)

// decidePermission sends d to the session's harness. The request must
// be pending in the session's tree (the hub refuses one that is not).
func (r *sessionRun) decidePermission(ctx context.Context, d *harnessv1.PermissionDecision) error {
	r.mu.Lock()
	sess, closing := r.session, r.closing
	r.mu.Unlock()
	if sess == nil || closing {
		return errPermissionNoHarness
	}
	pr, ok := sess.(permissionResponder)
	if !ok {
		return errPermissionsUnsupported
	}
	err := pr.RespondPermission(ctx, d)
	switch {
	case errors.Is(err, hub.ErrNotPending), errors.Is(err, hub.ErrInvalidDecision):
		return errPermissionNotPending
	case errors.Is(err, hub.ErrPermissionsUnsupported):
		return errPermissionsUnsupported
	case errors.Is(err, hub.ErrNotConnected):
		return errPermissionNoHarness
	}
	return err
}

// AnswerPermission is POST .../conversations/{conversationID}/permissions/{requestID}:
// a person allows or denies a tool call the session's agent is
// holding. 409 when the request is not pending (answered, or its agent
// ended or lost contact) or the session is not in flight here; the
// request stays as it was.
func (a *SessionAPI) AnswerPermission(ctx context.Context, in *AnswerPermissionInput) (*AnswerPermissionOutput, error) {
	defer a.wakeStream(in.SessionID)
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	row, err := a.participantSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	r := a.runner.activeSession(uuidString(row.ID))
	if r == nil {
		return nil, huma.Error409Conflict(errSessionEnded.Error())
	}
	// A personal tool's prompt is the owner's alone (IMM-2748).
	personal, err := r.checkPersonalAnswer(row, in.RequestID, by)
	if err != nil {
		return nil, err
	}
	d := personDecision(in, by)
	if personal {
		// No "for this session" rule may make a personal tool prompt-free.
		d.SuggestionIds = nil
	}
	switch err := r.decidePermission(ctx, d); {
	case errors.Is(err, errPermissionNotPending), errors.Is(err, errPermissionsUnsupported), errors.Is(err, errPermissionNoHarness):
		return nil, huma.Error409Conflict(err.Error())
	case err != nil:
		a.log.Warn("send permission decision failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return nil, huma.Error503ServiceUnavailable("the decision was not delivered; the request is still pending, try again")
	}
	a.log.Info("permission prompt answered",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.String("permission_request_id", in.RequestID),
		zap.Bool("allow", in.Body.Allow),
		zap.String("answerer", by))
	out := &AnswerPermissionOutput{}
	out.Body.RequestID, out.Body.Allow = in.RequestID, in.Body.Allow
	return out, nil
}

// personDecision is the PermissionDecision for a person's answer in, by the
// subject by.
func personDecision(in *AnswerPermissionInput, by string) *harnessv1.PermissionDecision {
	d := &harnessv1.PermissionDecision{
		RequestId:  in.RequestID,
		Allow:      in.Body.Allow,
		Message:    strings.TrimSpace(in.Body.Message),
		AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON,
		Answerer:   by,
	}
	if in.Body.Allow {
		// Rules apply only with an allow (PermissionDecision.suggestion_ids).
		d.SuggestionIds = in.Body.SuggestionIDs
	}
	return d
}

// AnswerPermissionInput is the request of POST .../permissions/{requestID}.
type AnswerPermissionInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	RequestID string `path:"requestID" minLength:"1" maxLength:"200" doc:"The request id, from the live view's permission_requests or a permission_requested event."`
	Body      struct {
		Allow         bool     `json:"allow" doc:"true runs the tool call; false denies it."`
		Message       string   `json:"message,omitempty" maxLength:"2000" doc:"On a deny, the reason the agent is given, verbatim; it is not redacted, so do not put secrets in it. Empty gives a standard reason."`
		SuggestionIDs []string `json:"suggestion_ids,omitempty" maxItems:"16" doc:"With an allow, the request's suggestions to apply for the rest of the session, by id; ignored with a deny."`
	}
}

// AnswerPermissionOutput is the response of POST .../permissions/{requestID}.
type AnswerPermissionOutput struct {
	Body struct {
		RequestID string `json:"request_id"`
		Allow     bool   `json:"allow" doc:"The decision as sent. The harness's permission_resolved event is the record of how the call ended."`
	}
}

// LabPermissionRequest is a tool call an agent holds for a decision
// (PermissionRequested, IMM-2063).
type LabPermissionRequest struct {
	RequestID      string                    `json:"request_id"`
	ToolCallID     string                    `json:"tool_call_id"`
	ToolName       string                    `json:"tool_name"`
	InputJSON      string                    `json:"input_json" doc:"The proposed tool input as JSON, cut when input_truncated."`
	InputTruncated bool                      `json:"input_truncated" doc:"The harness cut input_json at 64 KiB, so it is not the whole input."`
	Suggestions    []LabPermissionSuggestion `json:"suggestions" nullable:"false" doc:"Rules an allow can apply for the rest of the session."`
	Answered       bool                      `json:"answered" doc:"A decision was sent and the harness has not confirmed it yet."`
	AlwaysAllow    []LabAlwaysAllowOption    `json:"always_allow" nullable:"false" doc:"The rules Always allow can store for this call (IMM-2417): the harness's suggestions when it offers any, else one built from the call. Empty when none can be stored safely, or the harness cannot take project rules, and then the prompt offers no Always allow."`
	// listedAt is when the hub first listed it (state.PermissionRequest.ListedAt).
	listedAt  time.Time
	ExpiresAt *time.Time `json:"expires_at,omitempty" doc:"When the request is denied if nobody has answered it (IMM-2012): when the server first listed it plus the server's permission timeout. A reconnect or resync does not move it. Absent where no timeout applies."`
}

// LabPermissionSuggestion is one rule a LabPermissionRequest offers.
type LabPermissionSuggestion struct {
	ID    string `json:"id"`
	Allow bool   `json:"allow"`
	Rule  string `json:"rule" doc:"The rule in words, such as allow Bash(npm test:*) for this session."`
}
