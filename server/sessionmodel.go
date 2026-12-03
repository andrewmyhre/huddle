package server

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// ConversationModelPath changes a session's provider and model (IMM-2716).
const ConversationModelPath = ConversationPath + "/model"

// NoticeModelChanged is the notice stored in a session's stream when its
// model changed (IMM-2716).
const NoticeModelChanged = "model_changed"

// ChangeModelInput is the request of PUT .../conversations/{conversationID}/model.
type ChangeModelInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	Body      struct {
		ProviderID     string `json:"provider_id,omitempty" required:"false" doc:"The provider to run the conversation on, by id or name. Needs model too: a model on one provider says nothing about another."`
		Model          string `json:"model,omitempty" required:"false" doc:"The model to run the conversation on. Alone: the conversation's own provider with that model. With subscription_id: one of the subscription's models (GET .../providers lists them)."`
		SubscriptionID string `json:"subscription_id,omitempty" required:"false" format:"uuid" doc:"Switch the conversation onto one of your own Claude subscriptions (IMM-2968), with model and no provider_id. Only the conversation's owner, only while it is idle (409 otherwise), only an active subscription of theirs (404 for another's, 409 when it is not signed in), and 409 when the project only allows providers that are not Anthropic's. The conversation keeps its history and is a conversation on a subscription from then on: it cannot be switched back to a provider."`
	}
}

// ChangeModel is PUT .../conversations/{conversationID}/model (IMM-2716):
// the session runs on another provider and/or model from its next launch,
// with its history. It takes the checks of a create (checkChoice: the
// provider, the project's allowed providers and models) and Stop's rights. A
// session with a harness running here is restarted by the same request, as
// Restart does it (a Stop, then the reopen that records end_reason restart,
// so the permission mode is kept), with the new choice written between the
// two: a turn in flight ends as a stop ends it. A session with no harness
// (idle, interrupted or stopped) only has the choice stored; it takes effect at
// its next launch or resume. The relaunch resumes the same SDK session, whose
// transcript lives in the project's sessions volume under the session id and
// not under a model or provider, so the history comes with it. A choice the
// session already has changes nothing and writes nothing. Every change is
// audited (kind session_model) and leaves a notice in the stream.
// 409: single-reply, ended (failed), in flight on another server, or moved
// meanwhile. 422: neither provider_id nor model, or the project may not
// use the choice.
func (a *SessionAPI) ChangeModel(ctx context.Context, in *ChangeModelInput) (*ConversationOutput, error) {
	defer a.wakeStream(in.SessionID)
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	row, err := a.participantSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	if row.SingleReply {
		return nil, huma.Error409Conflict(errSingleReply.Error())
	}
	project, err := a.project(ctx, uuidString(row.ProjectID))
	if err != nil {
		return nil, err
	}
	var p labPlan
	if strings.TrimSpace(in.Body.SubscriptionID) != "" {
		if p, err = a.subscriptionSwitchPlan(ctx, row, project, by, in); err != nil {
			return nil, err
		}
	} else {
		choice, err := redirectChoice(row, in.Body.ProviderID, in.Body.Model)
		if err != nil {
			return nil, err
		}
		if p, err = a.checkChoice(ctx, project, row.HarnessKind, choice); err != nil {
			return nil, err
		}
	}
	if p.subscription == "" && row.ProviderID == p.provider.ID && row.Model == p.cfg.Model {
		return a.detail(ctx, row)
	}
	defer a.listingChanged(row.ProjectID)
	if a.runner.activeSession(uuidString(row.ID)) != nil {
		return a.changeModelRestart(ctx, row, p, by, in)
	}
	return a.changeModelStored(ctx, row, p, by)
}

// subscriptionSwitchPlan is the plan of switching row, a conversation on a
// provider, onto the caller's own Claude subscription (IMM-2968). The checks
// run in an order that leaks nothing: the owner alone (a participant, another
// user or a project token is 403, whose plan it is not theirs to spend), then
// a conversation already on a subscription (it keeps it: 422, as a redirect),
// then idle (409: a turn in flight is not interrupted by this), then the
// choice as a create makes it (an active subscription of the caller's, a
// Claude model of SubscriptionModels, the project's restriction).
func (a *SessionAPI) subscriptionSwitchPlan(ctx context.Context, row sqlc.Session, project sqlc.Project, by string, in *ChangeModelInput) (labPlan, error) {
	switch {
	case strings.HasPrefix(by, "token:") || by != row.CreatedBy:
		return labPlan{}, huma.Error403Forbidden("only the owner of the conversation can switch it onto their Claude subscription")
	case isSubscriptionSession(row):
		return labPlan{}, errSubscriptionModelChange()
	case sessionInFlightStatus(row.Status) || !switchableStatus(row.Status):
		return labPlan{}, huma.Error409Conflict("the conversation can only be switched onto a Claude subscription while no turn is running (it is " + row.Status + ")")
	}
	if err := a.checkAnthropicSource(ctx, row, project); err != nil {
		return labPlan{}, err
	}
	choice, err := subscriptionChoice(in.Body.ProviderID, in.Body.Model, in.Body.SubscriptionID, by)
	if err != nil {
		return labPlan{}, err
	}
	if !slices.Contains(SubscriptionModels, choice.model) {
		return labPlan{}, huma.Error422UnprocessableEntity("model must be one of " + strings.Join(SubscriptionModels, ", ") + " on a Claude subscription")
	}
	return a.checkChoice(ctx, project, row.HarnessKind, choice)
}

// switchableStatus is a status with no turn: idle, interrupted or stopped (the
// statuses ChangeSessionModel's fence admits). Only running and queued carry one.
func switchableStatus(status string) bool {
	return status == SessionIdle || status == SessionInterrupted || status == SessionStopped
}

// errSwitchSourceNotAnthropic refuses the switch of a session whose history
// another kind of provider wrote.
func errSwitchSourceNotAnthropic() error {
	return huma.Error422UnprocessableEntity("Only a session on an Anthropic provider can move to your subscription: its history was written by another kind of provider, which Anthropic may refuse to continue, and there is no way back. Start a new session on the subscription instead.")
}

// checkAnthropicSource is nil only for a session whose current provider is an
// Anthropic API-key provider (IMM-2968): the harness resumes the transcript
// unchanged and Anthropic rejects thinking blocks it did not sign, so history
// from Ollama, DeepSeek, an OpenAI-compatible endpoint or LiteLLM may fail the
// first reply, and the switch cannot be undone. A deleted provider is refused too.
func (a *SessionAPI) checkAnthropicSource(ctx context.Context, row sqlc.Session, project sqlc.Project) error {
	if !row.ProviderID.Valid {
		return errSwitchSourceNotAnthropic()
	}
	choices, err := a.q.ListProviderChoices(ctx, project.OrganizationID)
	if err != nil {
		return a.internal(ctx, "list provider choices", err)
	}
	for _, c := range choices {
		if c.ID == row.ProviderID {
			if ProviderKind(c.Kind) == KindAnthropicAPIKey {
				return nil
			}
			break
		}
	}
	return errSwitchSourceNotAnthropic()
}

// changeModelStored stores the choice of a session with no run here.
func (a *SessionAPI) changeModelStored(ctx context.Context, row sqlc.Session, p labPlan, by string) (*ConversationOutput, error) {
	return a.changeLaunchStored(ctx, row, func(cur sqlc.Session) (sqlc.Session, error) {
		return a.writeModel(ctx, cur, p, by)
	})
}

// changeModelRestart is the restart of a running session onto the choice.
func (a *SessionAPI) changeModelRestart(ctx context.Context, row sqlc.Session, p labPlan, by string, in *ChangeModelInput) (*ConversationOutput, error) {
	if p.subscription != "" {
		// The status was read before the checks; a turn that began since must
		// not be stopped by a switch that is for a session with none.
		cur, err := a.q.GetSession(ctx, row.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errNoSuchSession()
		}
		if err != nil {
			return nil, a.internal(ctx, "read session", err)
		}
		if !switchableStatus(cur.Status) {
			return nil, huma.Error409Conflict("a turn started since: the conversation can only be switched onto a Claude subscription while no turn is running (it is " + cur.Status + ")")
		}
	}
	return a.changeLaunchRestart(ctx, row, &SessionInput{ProjectID: in.ProjectID, SessionID: in.SessionID}, "model", func(cur sqlc.Session) (sqlc.Session, error) {
		return a.writeModel(ctx, cur, p, by)
	})
}

// changeLaunchStored stores a change to what a session launches with
// (its model, IMM-2716, or its image, IMM-2780) for a session with no run
// here: write is the fenced write of the change, run on the row read under
// the resume mark. The mark is held so no resume launches between the
// checks and the write.
func (a *SessionAPI) changeLaunchStored(ctx context.Context, row sqlc.Session, write func(cur sqlc.Session) (sqlc.Session, error)) (*ConversationOutput, error) {
	id := uuidString(row.ID)
	done, err := a.holdResumeMark(ctx, id)
	if err != nil {
		return nil, err
	}
	defer done()
	if a.runner.activeSession(id) != nil {
		return nil, huma.Error409Conflict(errRedirectMoved.Error())
	}
	// As stopDormant: a harness still up elsewhere (an idle session on
	// another server keeps its harness) means a run there owns the session.
	live, err := a.runner.liveHarnesses(ctx, id)
	switch {
	case err != nil:
		a.log.Warn("session: list its harnesses failed", zap.Error(err))
		return nil, huma.Error503ServiceUnavailable("could not check for a harness still running for the conversation; try again")
	case len(live) > 0:
		return nil, huma.Error409Conflict(errDeleteHarnessLive.Error())
	}
	cur, err := a.q.GetSession(ctx, row.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchSession()
	}
	if err != nil {
		return nil, a.internal(ctx, "read session", err)
	}
	updated, err := write(cur)
	if err != nil {
		return nil, err
	}
	return a.detail(ctx, updated)
}

// changeLaunchRestart is the restart of a running session onto a change to
// what it launches with: Restart's Stop, the change written on the stopped
// row, then the reopen. what names the change in the log.
func (a *SessionAPI) changeLaunchRestart(ctx context.Context, row sqlc.Session, in *SessionInput, what string, write func(cur sqlc.Session) (sqlc.Session, error)) (*ConversationOutput, error) {
	if _, err := a.Stop(ctx, in); err != nil {
		return nil, err
	}
	cur, err := a.q.GetSession(ctx, row.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchSession()
	}
	if err != nil {
		return nil, a.internal(ctx, "read session", err)
	}
	// Near-equivalent: Stop waited for the run to finish, so the row is
	// stopped unless a resume landed in this window; the generation and
	// status fence of the write refuses that anyway, so this only gives the
	// clearer answer.
	if cur.Status != SessionStopped {
		// Stop answered, then another request moved it (a resume): the
		// change was not written, so say so rather than answer as if it were.
		return nil, huma.Error409Conflict(errRedirectMoved.Error())
	}
	updated, err := write(cur)
	if err != nil {
		return nil, err
	}
	out, err := a.reopenStopped(ctx, updated, SessionEndRestart)
	if err != nil {
		return nil, err
	}
	a.log.Info("session restarted onto another "+what,
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)))
	return out, nil
}

// writeModel writes p as cur's choice with its audit row, then stores the
// notice. cur has no harness: only idle, interrupted and stopped rows match.
func (a *SessionAPI) writeModel(ctx context.Context, cur sqlc.Session, p labPlan, by string) (sqlc.Session, error) {
	auditID, err := newUUID()
	if err != nil {
		return cur, a.internal(ctx, "mint audit id", err)
	}
	was := modelLabel(cur.ProviderName, cur.Model)
	got, err := a.q.ChangeSessionModel(ctx, sqlc.ChangeSessionModelParams{
		ProviderID: p.provider.ID, ProviderName: p.provider.Name, Model: p.cfg.Model, SubscriptionID: subscriptionUUID(p),
		ID: cur.ID, Generation: cur.Generation, OldProviderID: cur.ProviderID, OldModel: cur.Model,
		AuditID: auditID, ChangedBy: by, OldLabel: was,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		now, gerr := a.q.GetSession(ctx, cur.ID)
		switch {
		case errors.Is(gerr, pgx.ErrNoRows):
			return cur, errNoSuchSession()
		case gerr != nil:
			return cur, a.internal(ctx, "read session", gerr)
		case sessionInFlightStatus(now.Status):
			return cur, huma.Error409Conflict(errRunningElsewhere.Error())
		case !sessionResumable(now.Status) && now.Status != SessionStopped:
			return cur, huma.Error409Conflict(errSessionEnded.Error() + " (" + now.Status + ") and its model cannot be changed")
		}
		return cur, huma.Error409Conflict(errRedirectMoved.Error())
	}
	if err != nil {
		return cur, a.internal(ctx, "change session model", err)
	}
	updated := sqlc.Session(got)
	a.storedNotice(ctx, updated, SessionNotice{
		Code: NoticeModelChanged,
		Text: "Model changed from " + was + " to " + modelLabel(p.provider.Name, p.cfg.Model),
	})
	a.log.Info("session model changed",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(cur.ID)),
		zap.String("by", by),
		zap.String("model", p.cfg.Model))
	return updated, nil
}

// modelLabel is a provider and model as the audit row and the notice name them.
func modelLabel(provider, model string) string {
	if provider == "" {
		return model
	}
	return provider + "/" + model
}
