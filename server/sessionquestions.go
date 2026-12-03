package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/state"
)

// Agent questions (IMM-2015, IMM-2016). A session's harness runs with
// AskPermissionEnv set, so the agent's questions to a person (the Claude
// SDK's AskUserQuestion tool) are held for an answer instead of denied: the
// harness sends QuestionAsked, the live view lists it
// (LabAgent.QuestionRequests) and the session log stores it under its
// own kind, question_asked, so the question stays in the history once it is
// answered. A person with AgentMessages: Create in the project answers it
// through AnswerQuestion, which forwards a QuestionAnswer to the harness
// through the hub, straight to the held call and never through the message
// queue; the harness's QuestionAnswered, stored as question_answered, is
// the record of what was answered, by whom, and the text the model got.
//
// Every viewer of a session reads the same stored events and the same
// live view, so a question and its answer reach every open browser on its
// next poll of the session (the UI polls once a second while the
// session is live).
//
// answerQuestion is the one place an answer is sent, by a person here and
// by the server-side deadline for held calls (IMM-2177, heldcalls.go,
// answered_by TIMEOUT), so both go through the same checks and the same
// audit, and the hub lets exactly one of them win.

// questionResponder is a LabSession that takes question answers: the hub's
// Session.
type questionResponder interface {
	RespondQuestion(ctx context.Context, answer *harnessv1.QuestionAnswer) error
}

// Errors of answerQuestion.
var (
	// errQuestionNotPending: no agent of the session holds the
	// question, it was answered already, its agent is LOST or terminal, or
	// the harness has ended (hub.ErrNotPending).
	errQuestionNotPending = errors.New("the question is not pending: it was answered already, or its agent has ended or lost contact")
	// errQuestionsUnsupported: the harness takes no answers.
	errQuestionsUnsupported = errors.New("this conversation's harness does not take question answers")
)

// errQuestionReplies is an answer that does not fit its question: the
// wrong number of replies, an option the question does not offer, or a
// reply with nothing in it. The handler answers 422.
type errQuestionReplies struct{ msg string }

func (e errQuestionReplies) Error() string { return e.msg }

// answerQuestion sends a to the session's harness, after checking it
// against the question it answers. The question must be pending in the
// session's tree (the hub refuses one that is not).
func (r *sessionRun) answerQuestion(ctx context.Context, a *harnessv1.QuestionAnswer) error {
	r.mu.Lock()
	sess, closing := r.session, r.closing
	r.mu.Unlock()
	if sess == nil || closing {
		return errPermissionNoHarness
	}
	qr, ok := sess.(questionResponder)
	if !ok {
		return errQuestionsUnsupported
	}
	q, ok := pendingQuestion(sess.View(), a.GetRequestId())
	if !ok {
		return errQuestionNotPending
	}
	if err := checkReplies(q, a.GetReplies()); err != nil {
		return err
	}
	err := qr.RespondQuestion(ctx, a)
	switch {
	case errors.Is(err, hub.ErrNotPending), errors.Is(err, hub.ErrInvalidAnswer):
		return errQuestionNotPending
	case errors.Is(err, hub.ErrQuestionsUnsupported):
		return errQuestionsUnsupported
	case errors.Is(err, hub.ErrNotConnected):
		return errPermissionNoHarness
	}
	return err
}

// pendingQuestion finds the held question with this id anywhere in v.
func pendingQuestion(v state.View, requestID string) (state.QuestionRequest, bool) {
	var walk func([]*state.Node) (state.QuestionRequest, bool)
	walk = func(ns []*state.Node) (state.QuestionRequest, bool) {
		for _, n := range ns {
			for _, q := range n.QuestionRequests {
				if q.RequestID == requestID {
					return q, true
				}
			}
			if q, ok := walk(n.Children); ok {
				return q, true
			}
		}
		return state.QuestionRequest{}, false
	}
	return walk(v.Roots)
}

// checkReplies checks that replies answer q: one reply per question, in
// order; each picks only options its question offers, at most one unless it
// is multi_select, and not the same one twice; a discuss reply picks none;
// and every reply says something: an option, a custom answer, or discuss.
// A single-select question takes an option or a custom answer, not both.
func checkReplies(q state.QuestionRequest, replies []*harnessv1.QuestionReply) error {
	if len(replies) != len(q.Questions) {
		return errQuestionReplies{fmt.Sprintf("the question asks %d questions; answer each of them, in order (got %d answers)", len(q.Questions), len(replies))}
	}
	for i, r := range replies {
		qq := q.Questions[i]
		n := i + 1
		labels := make(map[string]bool, len(qq.Options))
		for _, o := range qq.Options {
			labels[o.Label] = true
		}
		seen := map[string]bool{}
		for _, s := range r.GetSelected() {
			if !labels[s] {
				return errQuestionReplies{fmt.Sprintf("answer %d picks %q, which question %d does not offer", n, s, n)}
			}
			if seen[s] {
				return errQuestionReplies{fmt.Sprintf("answer %d picks %q twice", n, s)}
			}
			seen[s] = true
		}
		switch {
		case r.GetDiscuss() && len(r.GetSelected()) > 0:
			return errQuestionReplies{fmt.Sprintf("answer %d is None of these / discuss, so it cannot also pick an option", n)}
		case !qq.MultiSelect && len(r.GetSelected()) > 1:
			return errQuestionReplies{fmt.Sprintf("question %d takes one option, not %d", n, len(r.GetSelected()))}
		case !qq.MultiSelect && len(r.GetSelected()) == 1 && r.GetCustom() != "":
			return errQuestionReplies{fmt.Sprintf("question %d takes one option or your own answer, not both", n)}
		case !r.GetDiscuss() && len(r.GetSelected()) == 0 && r.GetCustom() == "":
			return errQuestionReplies{fmt.Sprintf("answer %d is empty: pick an option, give your own answer, or choose None of these / discuss", n)}
		}
	}
	return nil
}

// AnswerQuestion is POST .../conversations/{conversationID}/questions/{requestID}:
// a person answers the questions the session's agent is holding. 409
// when the question is not pending (answered, or its agent ended or lost
// contact) or the session is not in flight here; 422 when the answer
// does not fit the question. Either way the question stays as it was.
func (a *SessionAPI) AnswerQuestion(ctx context.Context, in *AnswerQuestionInput) (*AnswerQuestionOutput, error) {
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
	answer := personAnswer(in, by)
	var bad errQuestionReplies
	switch err := r.answerQuestion(ctx, answer); {
	case errors.As(err, &bad):
		return nil, huma.Error422UnprocessableEntity(bad.msg)
	case errors.Is(err, errQuestionNotPending), errors.Is(err, errQuestionsUnsupported), errors.Is(err, errPermissionNoHarness):
		return nil, huma.Error409Conflict(err.Error())
	case err != nil:
		a.log.Warn("send question answer failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return nil, huma.Error503ServiceUnavailable("the answer was not delivered; the question is still pending, try again")
	}
	// The answer text is the person's words, so it is not logged.
	a.log.Info("agent question answered",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.String("question_request_id", in.RequestID),
		zap.Int("answers", len(answer.GetReplies())),
		zap.String("answerer", by))
	out := &AnswerQuestionOutput{}
	out.Body.RequestID = in.RequestID
	out.Body.Answers = make([]QuestionReplyBody, 0, len(answer.GetReplies()))
	for _, r := range answer.GetReplies() {
		out.Body.Answers = append(out.Body.Answers, QuestionReplyBody{
			Selected: append([]string{}, r.GetSelected()...), Custom: r.GetCustom(), Discuss: r.GetDiscuss(),
		})
	}
	return out, nil
}

// personAnswer is the QuestionAnswer for a person's answer in, by the
// subject by. Custom text is trimmed.
func personAnswer(in *AnswerQuestionInput, by string) *harnessv1.QuestionAnswer {
	a := &harnessv1.QuestionAnswer{
		RequestId:  in.RequestID,
		AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON,
		Answerer:   by,
	}
	for _, r := range in.Body.Answers {
		a.Replies = append(a.Replies, &harnessv1.QuestionReply{
			Selected: append([]string(nil), r.Selected...),
			Custom:   strings.TrimSpace(r.Custom),
			Discuss:  r.Discuss,
		})
	}
	return a
}

// QuestionReplyBody is a person's reply to one question.
type QuestionReplyBody struct {
	Selected []string `json:"selected,omitempty" nullable:"false" maxItems:"16" doc:"The labels of the options picked: at most one unless the question is multi_select. Empty with discuss."`
	Custom   string   `json:"custom,omitempty" maxLength:"2000" doc:"Your own answer, instead of an option (or, for a multi_select question, as well as options). With discuss, a note that goes with it."`
	Discuss  bool     `json:"discuss,omitempty" doc:"None of these / discuss: no option fits and you want to talk it over. The agent is told so, and asked not to assume an answer."`
}

// AnswerQuestionInput is the request of POST .../questions/{requestID}.
type AnswerQuestionInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	RequestID string `path:"requestID" minLength:"1" maxLength:"200" doc:"The question's request id, from the live view's question_requests or a question_asked event."`
	Body      struct {
		Answers []QuestionReplyBody `json:"answers" nullable:"false" minItems:"1" maxItems:"16" doc:"One answer per question asked, in the order asked."`
	}
}

// AnswerQuestionOutput is the response of POST .../questions/{requestID}.
type AnswerQuestionOutput struct {
	Body struct {
		RequestID string              `json:"request_id"`
		Answers   []QuestionReplyBody `json:"answers" nullable:"false" doc:"The answers as sent. The harness's question_answered event is the record of what the agent was given."`
	}
}

// LabQuestionRequest is a question an agent holds for an answer
// (QuestionAsked, IMM-2015).
type LabQuestionRequest struct {
	RequestID  string        `json:"request_id"`
	ToolCallID string        `json:"tool_call_id"`
	Questions  []LabQuestion `json:"questions" nullable:"false"`
	Answered   bool          `json:"answered" doc:"An answer was sent and the harness has not confirmed it yet."`
	// listedAt is when the hub first listed it (state.QuestionRequest.ListedAt).
	listedAt  time.Time
	ExpiresAt *time.Time `json:"expires_at,omitempty" doc:"When the question times out if nobody has answered it (IMM-2177): when the server first listed it plus the server's permission timeout, which questions share. The agent is then told nobody answered in time. A reconnect or resync does not move it. Absent where no timeout applies."`
}

// LabQuestion is one question of a LabQuestionRequest.
type LabQuestion struct {
	Question    string              `json:"question"`
	Header      string              `json:"header" doc:"A very short label for the question."`
	MultiSelect bool                `json:"multi_select" doc:"More than one option may be picked."`
	Options     []LabQuestionOption `json:"options" nullable:"false"`
}

// LabQuestionOption is one choice of a LabQuestion.
type LabQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

// labQuestionRequest converts a held question for the API.
func labQuestionRequest(q state.QuestionRequest) LabQuestionRequest {
	out := LabQuestionRequest{RequestID: q.RequestID, ToolCallID: q.ToolCallID, Answered: q.Answer != nil, listedAt: q.ListedAt,
		Questions: make([]LabQuestion, 0, len(q.Questions))}
	for _, qq := range q.Questions {
		lq := LabQuestion{Question: qq.Text, Header: qq.Header, MultiSelect: qq.MultiSelect,
			Options: make([]LabQuestionOption, 0, len(qq.Options))}
		for _, o := range qq.Options {
			lq.Options = append(lq.Options, LabQuestionOption{Label: o.Label, Description: o.Description})
		}
		out.Questions = append(out.Questions, lq)
	}
	return out
}
