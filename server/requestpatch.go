package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The request queue's changes (IMM-1996). A request is a session
// message the agent has not taken in yet. Changing the queue needs
// Requests: Patch in the message's project (cmd/huddle-go/routes.go).

// ProcessNextInput is the request of POST .../messages/{n}/process-next.
type ProcessNextInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	N         int    `path:"n" minimum:"1" doc:"The message's number in the conversation (ConversationMessage.n)."`
}

// ProcessNextOutput is the response of POST .../messages/{n}/process-next.
type ProcessNextOutput struct {
	Body struct {
		Message ConversationMessage `json:"message" doc:"The message as it is now."`
	}
}

// requestPatchable reports whether the caller may change the queue position
// of a request its sender is createdBy. The route's guard has already
// checked Requests: Patch in the project, which reaches every request of
// it, or, failing that, its own variant Requests: PatchOwn (ownVariants in
// permission.go). A caller who passed only as PatchOwn is marked OwnOnly,
// and this refuses a request somebody else sent: the one place the check
// goes.
func requestPatchable(ctx context.Context, createdBy string) bool {
	if !OwnOnly(ctx) {
		return true
	}
	by, ok := actorFromContext(ctx)
	return ok && by == createdBy
}

// CancelQueuedInput is the request of POST .../messages/{n}/cancel.
type CancelQueuedInput = ProcessNextInput

// CancelQueuedOutput is the response of POST .../messages/{n}/cancel.
type CancelQueuedOutput = ProcessNextOutput

// CancelQueued is POST .../conversations/{conversationID}/messages/{n}/cancel
// (IMM-2786): it cancels one queued message the harness does not hold yet.
// The row is kept, settled as failed with failure "cancelled" (the history and
// the numbering stay, and the message is never sent), rather than deleted:
// that is how a queued message that never ran is already shown when a
// session ends, and a repeat then answers 409 like any message that is no
// longer queued. Same permission walk and 404 as ProcessNext. 409: the
// message is not queued (the agent took it in, or it was cancelled or never
// sent), the harness already holds it (the protocol cannot take it back), the
// session ended or its run lives on another server, a send now is cutting
// the turn, or the conversation is single-reply. Logged like the other
// request actions.
func (a *SessionAPI) CancelQueued(ctx context.Context, in *CancelQueuedInput) (*CancelQueuedOutput, error) {
	defer a.wakeStream(in.SessionID)
	row, err := a.participantProjectSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	msg, err := a.cancelQueued(ctx, row, in.N)
	if err != nil {
		return nil, err
	}
	a.log.Info("queued request cancelled",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.Int("n", in.N),
		zap.String("cancelled_by", actorOrEmpty(ctx)))
	out := &CancelQueuedOutput{}
	out.Body.Message = msg
	return out, nil
}

// actorOrEmpty is who the request is from, empty when unknown.
func actorOrEmpty(ctx context.Context) string {
	by, _ := actorFromContext(ctx)
	return by
}

// cancelQueued cancels message n of row, on the run that holds the session
// here (live) or in the store when none does, as processNext moves it.
func (a *SessionAPI) cancelQueued(ctx context.Context, row sqlc.Session, n int) (ConversationMessage, error) {
	for range 2 {
		if r := a.runner.activeSession(uuidString(row.ID)); r != nil {
			if by, ok := r.messageSender(n); ok && !requestPatchable(ctx, by) {
				return ConversationMessage{}, errNoSuchMessageHTTP()
			}
			m, err := r.cancelQueued(n)
			if errors.Is(err, errCancelSingleReply) {
				return ConversationMessage{}, huma.Error409Conflict(err.Error())
			}
			return m, a.processNextError(ctx, err)
		}
		cur, err := a.q.GetSession(ctx, row.ID)
		if err != nil {
			return ConversationMessage{}, a.internal(ctx, "read session", err)
		}
		switch {
		case sessionResumable(cur.Status):
		case sessionInFlightStatus(cur.Status):
			return ConversationMessage{}, huma.Error409Conflict("the conversation's run is on another server, which owns its queue; try again there")
		default:
			return ConversationMessage{}, huma.Error409Conflict(errSessionEnded.Error())
		}
		msgs, err := a.q.ListSessionMessages(ctx, row.ID)
		if err != nil {
			return ConversationMessage{}, a.internal(ctx, "list session messages", err)
		}
		var m *sqlc.SessionMessage
		for i := range msgs {
			if int(msgs[i].N) == n {
				m = &msgs[i]
			}
		}
		switch {
		case m == nil, !requestPatchable(ctx, m.CreatedBy):
			return ConversationMessage{}, errNoSuchMessageHTTP()
		case !m.Queued:
			return ConversationMessage{}, huma.Error409Conflict(errMessageNotQueued.Error())
		case cur.SingleReply:
			return ConversationMessage{}, huma.Error409Conflict(errCancelSingleReply.Error())
		}
		changed, err := a.q.CancelQueuedSessionMessage(ctx, sqlc.CancelQueuedSessionMessageParams{
			SessionID: row.ID, N: m.N,
			CompletedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}, Error: cancelledQueuedError,
		})
		if err != nil {
			return ConversationMessage{}, a.internal(ctx, "cancel queued session message", err)
		}
		if changed == 0 {
			// Resumed, or the message left the queue, since the read.
			continue
		}
		m.Queued, m.Failure, m.Error = false, failureCancelled, cancelledQueuedError
		m.CompletedAt = pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
		m.Success = pgtype.Bool{Bool: false, Valid: true}
		return sessionMessageFromRow(*m), nil
	}
	return ConversationMessage{}, huma.Error409Conflict("the conversation changed while the request was cancelled; try again")
}

// SendNowInput is the request of POST .../messages/{n}/send-now.
type SendNowInput = ProcessNextInput

// SendNowOutput is the response of POST .../messages/{n}/send-now.
type SendNowOutput = ProcessNextOutput

// SendNow is POST .../conversations/{conversationID}/messages/{n}/send-now
// (IMM-2026): it takes a queued message in at once. A message that waits for
// the turn running (held by the server, or sent to the harness and not yet
// taken in) makes this interrupt that turn: the harness completes it as
// failed with turn_interrupted and keeps running, nothing is requeued, and
// the waiting messages are taken in next; see sessionsendnow.go. With no
// turn running it is process next. It never touches another session.
// Same 404 as ProcessNext (and, for a PatchOwn-only caller, when the cut would
// fail another sender's request); 409 besides: the harness does not support
// interrupting a turn, no turn has started yet, or another interrupt of the
// session is in progress.
func (a *SessionAPI) SendNow(ctx context.Context, in *SendNowInput) (*SendNowOutput, error) {
	defer a.wakeStream(in.SessionID)
	row, err := a.participantProjectSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	msg, err := a.processNext(ctx, row, in.N, func(r *sessionRun) (ConversationMessage, error) { return r.sendNow(ctx, in.N) })
	if err != nil {
		return nil, err
	}
	a.log.Info("request sent now",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.Int("n", in.N))
	out := &SendNowOutput{}
	out.Body.Message = msg
	return out, nil
}

// ProcessNext is POST .../conversations/{conversationID}/messages/{n}/process-next:
// it puts a queued message at the top of its session's queue, behind
// anything the agent is already working on, and moves the session up
// its provider's line when it waits for a slot under the provider's
// concurrency limit. 404: no such message, or the session is another
// project's, or the caller may not change the request (the message's
// existence is not confirmed). 409: the message is not queued (the agent
// took it in, or it was never sent), the harness already holds it, the
// session ended, or its run lives on another server. Repeating it is
// a no-op that answers the same.
func (a *SessionAPI) ProcessNext(ctx context.Context, in *ProcessNextInput) (*ProcessNextOutput, error) {
	defer a.wakeStream(in.SessionID)
	// Not a.session: its own-only check is about who created the
	// session, and a request's own variant is about who sent it.
	row, err := a.participantProjectSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	msg, err := a.processNext(ctx, row, in.N, func(r *sessionRun) (ConversationMessage, error) { return r.processNext(in.N) })
	if err != nil {
		return nil, err
	}
	a.log.Info("request moved to the top of the queue",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.Int("n", in.N))
	out := &ProcessNextOutput{}
	out.Body.Message = msg
	return out, nil
}

// processNext moves message n of row to the top, on the run that holds the
// session here (live) or in the store when none does. Send now (IMM-2026)
// shares it: its live move also interrupts, its stored one is the same.
func (a *SessionAPI) processNext(ctx context.Context, row sqlc.Session, n int, live func(*sessionRun) (ConversationMessage, error)) (ConversationMessage, error) {
	// A session resumed between the two reads is in flight by the
	// second, so each way is tried at most twice.
	for range 2 {
		if r := a.runner.activeSession(uuidString(row.ID)); r != nil {
			// Check the sender on the run's own list before changing anything.
			if by, ok := r.messageSender(n); ok && !requestPatchable(ctx, by) {
				return ConversationMessage{}, errNoSuchMessageHTTP()
			}
			m, err := live(r)
			return m, a.processNextError(ctx, err)
		}
		cur, err := a.q.GetSession(ctx, row.ID)
		if err != nil {
			return ConversationMessage{}, a.internal(ctx, "read session", err)
		}
		switch {
		case sessionResumable(cur.Status):
		case sessionInFlightStatus(cur.Status):
			// Running, and no run here: another server runs it.
			return ConversationMessage{}, huma.Error409Conflict("the conversation's run is on another server, which owns its queue; try again there")
		default:
			return ConversationMessage{}, huma.Error409Conflict(errSessionEnded.Error())
		}
		msgs, err := a.q.ListSessionMessages(ctx, row.ID)
		if err != nil {
			return ConversationMessage{}, a.internal(ctx, "list session messages", err)
		}
		var m *sqlc.SessionMessage
		for i := range msgs {
			if int(msgs[i].N) == n {
				m = &msgs[i]
			}
		}
		switch {
		case m == nil, !requestPatchable(ctx, m.CreatedBy):
			return ConversationMessage{}, errNoSuchMessageHTTP()
		case !m.Queued:
			return ConversationMessage{}, huma.Error409Conflict(errMessageNotQueued.Error())
		}
		if top := topQueued(msgs); top != nil && top.N == m.N {
			return sessionMessageFromRow(*m), nil
		}
		changed, err := a.q.PrioritizeSessionMessage(ctx, sqlc.PrioritizeSessionMessageParams{SessionID: row.ID, N: m.N})
		if err != nil {
			return ConversationMessage{}, a.internal(ctx, "prioritize session message", err)
		}
		if changed == 0 {
			// Resumed, or the message left the queue, since the read.
			continue
		}
		return sessionMessageFromRow(*m), nil
	}
	return ConversationMessage{}, huma.Error409Conflict("the conversation changed while the request was moved; try again")
}

// topQueued is the queued message a resume would send first: the highest
// priority, the earliest on a tie. Nil when none is queued.
func topQueued(msgs []sqlc.SessionMessage) *sqlc.SessionMessage {
	var top *sqlc.SessionMessage
	for i := range msgs {
		if msgs[i].Queued && (top == nil || msgs[i].Priority > top.Priority) {
			top = &msgs[i]
		}
	}
	return top
}

func errNoSuchMessageHTTP() error { return huma.Error404NotFound(errNoSuchMessage.Error()) }

// processNextError is err of sessionRun.processNext as the response.
func (a *SessionAPI) processNextError(ctx context.Context, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errNoSuchMessage):
		return errNoSuchMessageHTTP()
	case errors.Is(err, errMessageNotQueued), errors.Is(err, errMessageSent), errors.Is(err, errSessionEnded),
		errors.Is(err, errInterruptUnsupported), errors.Is(err, errNoOpenTurn),
		errors.Is(err, errSendNowBusy), errors.Is(err, errSendNowStarting):
		return huma.Error409Conflict(err.Error())
	}
	return a.internal(ctx, "move request", err)
}

// messageSender is who sent message n of the run's launch or an earlier
// one, and whether it knows the message.
func (r *sessionRun) messageSender(n int) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.prompts {
		if r.prompts[i].n == n {
			return r.prompts[i].author, true
		}
	}
	for _, m := range r.priorMessages {
		if m.N == n {
			return m.CreatedBy, true
		}
	}
	return "", false
}

// RedirectInput is the request of POST .../messages/{n}/redirect.
type RedirectInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	N         int    `path:"n" minimum:"1" doc:"The message's number in the conversation (ConversationMessage.n)."`
	Body      struct {
		ProviderID string `json:"provider_id,omitempty" required:"false" doc:"The provider to move the conversation to, by id or name. Needs model too: a model on one provider says nothing about another."`
		Model      string `json:"model,omitempty" required:"false" doc:"The model to move the conversation to. Alone: the conversation's own provider with that model."`
	}
}

// RedirectOutput is the response of POST .../messages/{n}/redirect.
type RedirectOutput struct {
	Body struct {
		Message      ConversationMessage `json:"message" doc:"The message as it is now."`
		ProviderID   string              `json:"provider_id" doc:"The conversation's provider from now on."`
		ProviderName string              `json:"provider_name" doc:"The provider's name."`
		Model        string              `json:"model" doc:"The conversation's model from now on."`
	}
}

var (
	errTurnRunning     = errors.New("a turn of the conversation is running; a request can be redirected only while no turn is running")
	errHarnessStarting = errors.New("the conversation's harness is still starting; try again shortly")
	errRedirectMoved   = errors.New("the conversation changed while the request was redirected; try again")
)

// Redirect is POST .../conversations/{conversationID}/messages/{n}/redirect
// (IMM-2027): it moves the whole session to another provider and/or
// model, effective from its next turn, so the queued message n (and any
// other the session holds queued) is sent there, in the line of the new
// provider's slots. The provider and model belong to the session, so
// this is a change to it; its harness is relaunched on the new choice and
// resumes the session's session, which keeps the agent's history.
// Allowed only while no turn of the session is running. 404: as
// ProcessNext. 409: the message is not queued, a turn is running, the
// harness is starting, the session ended or runs on another server, or
// it changed meanwhile. 422: neither provider_id nor model, or the project may
// not use the choice (the checks of a create). A choice the session
// already has answers 200 as a repeat, after the same request-level checks,
// and is not logged as a redirect.
func (a *SessionAPI) Redirect(ctx context.Context, in *RedirectInput) (*RedirectOutput, error) {
	defer a.wakeStream(in.SessionID)
	row, err := a.participantProjectSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	project, err := a.project(ctx, uuidString(row.ProjectID))
	if err != nil {
		return nil, err
	}
	choice, err := redirectChoice(row, in.Body.ProviderID, in.Body.Model)
	if err != nil {
		return nil, err
	}
	// Not checkChoice's caller: the request must pass the same checks as a
	// create, against the session's own harness.
	p, err := a.checkChoice(ctx, project, row.HarnessKind, choice)
	if err != nil {
		return nil, err
	}
	m, err := a.redirect(ctx, row, in.N, p)
	if err != nil {
		return nil, err
	}
	// A repeat of the choice the session already has changed nothing.
	if row.ProviderID != p.provider.ID || row.Model != p.cfg.Model {
		a.log.Info("request redirected to another provider or model",
			zap.String("scope", logging.ScopeAPI),
			zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("session_id", uuidString(row.ID)),
			zap.Int("n", in.N),
			zap.String("provider_id", uuidString(p.provider.ID)),
			zap.String("model", p.cfg.Model))
	}
	out := &RedirectOutput{}
	out.Body.Message = m
	out.Body.ProviderID, out.Body.ProviderName, out.Body.Model = uuidString(p.provider.ID), p.provider.Name, p.cfg.Model
	return out, nil
}

// redirectChoice is the provider and model a redirect asks for. Neither: 422.
// Only a model: the session's own provider. A provider needs a model.
func redirectChoice(row sqlc.Session, providerID, model string) (sessionChoice, error) {
	if isSubscriptionSession(row) {
		// A conversation on a subscription keeps it (IMM-2958).
		return sessionChoice{}, errSubscriptionModelChange()
	}
	c := sessionChoice{provider: strings.TrimSpace(providerID), model: strings.TrimSpace(model)}
	switch {
	case c.provider == "" && c.model == "":
		return c, huma.Error422UnprocessableEntity("provider_id or model is required")
	case c.provider == "":
		if !row.ProviderID.Valid {
			return c, huma.Error422UnprocessableEntity("the conversation's provider has been deleted: pass provider_id and model")
		}
		c.provider = uuidString(row.ProviderID)
	case c.model == "":
		return c, huma.Error422UnprocessableEntity("model is required when provider_id is given")
	}
	return c, nil
}

// redirect switches row to p, for the queued message n, on the run that
// holds the session here or in the store when none does.
func (a *SessionAPI) redirect(ctx context.Context, row sqlc.Session, n int, p labPlan) (ConversationMessage, error) {
	id := uuidString(row.ID)
	if row.ProviderID == p.provider.ID && row.Model == p.cfg.Model {
		return a.redirectNoop(ctx, row, n)
	}
	// A resume (or a run) appearing between the two looks is tried again.
	for range 2 {
		if r := a.runner.activeSession(id); r != nil {
			m, err := a.redirectLive(ctx, r, n, p)
			if errors.Is(err, errRedirectMoved) {
				continue
			}
			return m, err
		}
		m, err := a.redirectStored(ctx, row, n, p)
		if errors.Is(err, errRedirectMoved) {
			continue
		}
		return m, err
	}
	return ConversationMessage{}, huma.Error409Conflict(errRedirectMoved.Error())
}

// redirectLive redirects the session r holds. The run stops sending
// first (r.holdRedirect), so the message cannot reach the old provider's
// harness after the checks; then the row is changed, fenced on the run's
// generation; then the run ends between turns and its queued messages are
// resumed (finish) from the row, on the new choice. A failed write still
// ends the run, which then resumes on the old choice: nothing is lost.
func (a *SessionAPI) redirectLive(ctx context.Context, r *sessionRun, n int, p labPlan) (ConversationMessage, error) {
	if by, ok := r.messageSender(n); ok && !requestPatchable(ctx, by) {
		return ConversationMessage{}, errNoSuchMessageHTTP()
	}
	if err := a.checkQueuedFit(ctx, r.id, p); err != nil {
		return ConversationMessage{}, err
	}
	m, err := r.holdRedirect(n)
	if err != nil {
		return ConversationMessage{}, a.redirectError(ctx, err)
	}
	defer r.endForRedirect()
	defer r.c.listing.notify(r.projectID)
	_, werr := a.q.RedirectSession(ctx, redirectParams(r.id, r.gen, p))
	switch {
	case errors.Is(werr, pgx.ErrNoRows):
		return ConversationMessage{}, huma.Error409Conflict(errRedirectMoved.Error())
	case werr != nil:
		return ConversationMessage{}, a.internal(ctx, "redirect session", werr)
	}
	return m, nil
}

// redirectStored redirects a session no run holds here. beginResume
// keeps a resume from reading the row between the check and the write; the
// automatic resume it turned away (settled as busy) is asked for again after.
func (a *SessionAPI) redirectStored(ctx context.Context, row sqlc.Session, n int, p labPlan) (ConversationMessage, error) {
	id := uuidString(row.ID)
	done, ok := a.runner.beginResume(id)
	if !ok {
		return ConversationMessage{}, huma.Error409Conflict("the conversation is being resumed; try again shortly")
	}
	defer func() {
		done()
		a.runner.resumeLater(id, nil, 0)
	}()
	if a.runner.activeSession(id) != nil {
		return ConversationMessage{}, errRedirectMoved
	}
	cur, err := a.q.GetSession(ctx, row.ID)
	if err != nil {
		return ConversationMessage{}, a.internal(ctx, "read session", err)
	}
	switch {
	case sessionResumable(cur.Status):
	case sessionInFlightStatus(cur.Status):
		return ConversationMessage{}, huma.Error409Conflict("the conversation's run is on another server, which owns its queue; try again there")
	default:
		return ConversationMessage{}, huma.Error409Conflict(errSessionEnded.Error())
	}
	msgs, err := a.q.ListSessionMessages(ctx, row.ID)
	if err != nil {
		return ConversationMessage{}, a.internal(ctx, "list session messages", err)
	}
	var m *sqlc.SessionMessage
	for i := range msgs {
		if int(msgs[i].N) == n {
			m = &msgs[i]
		}
	}
	switch {
	case m == nil, !requestPatchable(ctx, m.CreatedBy):
		return ConversationMessage{}, errNoSuchMessageHTTP()
	case !m.Queued:
		return ConversationMessage{}, huma.Error409Conflict(errMessageNotQueued.Error())
	}
	if err := a.checkQueuedFit(ctx, cur.ID, p); err != nil {
		return ConversationMessage{}, err
	}
	defer a.listingChanged(cur.ProjectID)
	_, err = a.q.RedirectSession(ctx, redirectParams(cur.ID, cur.Generation, p))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ConversationMessage{}, errRedirectMoved
	case err != nil:
		return ConversationMessage{}, a.internal(ctx, "redirect session", err)
	}
	return sessionMessageFromRow(*m), nil
}

func redirectParams(id pgtype.UUID, gen int64, p labPlan) sqlc.RedirectSessionParams {
	return sqlc.RedirectSessionParams{
		ID: id, Generation: gen, ProviderID: p.provider.ID, ProviderName: p.provider.Name, Model: p.cfg.Model,
	}
}

// checkQueuedFit refuses a move that the session's queued messages
// cannot make. A redirect moves the whole session, so every queued
// message goes with it: a caller who holds only Requests: PatchOwn may do
// it only if every one of them is its own (404, as process next answers for
// a request it may not reach, so the other's message is not confirmed). And
// 422 for one with a temperature the new provider refuses (a create checks
// the same for its own message).
func (a *SessionAPI) checkQueuedFit(ctx context.Context, id pgtype.UUID, p labPlan) error {
	msgs, err := a.q.ListSessionMessages(ctx, id)
	if err != nil {
		return a.internal(ctx, "list session messages", err)
	}
	for _, m := range msgs {
		if m.Queued && !requestPatchable(ctx, m.CreatedBy) {
			return errNoSuchMessageHTTP()
		}
	}
	for _, m := range msgs {
		if !m.Queued || !m.Temperature.Valid {
			continue
		}
		t := m.Temperature.Float64
		if err := checkTemperature(p, &t); err != nil {
			return prefixError(fmt.Sprintf("queued message %d: ", m.N), err)
		}
	}
	return nil
}

// redirectError is err of sessionRun.holdRedirect as the response.
func (a *SessionAPI) redirectError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, errNoSuchMessage):
		return errNoSuchMessageHTTP()
	case errors.Is(err, errMessageNotQueued), errors.Is(err, errMessageSent), errors.Is(err, errSessionEnded),
		errors.Is(err, errTurnRunning), errors.Is(err, errHarnessStarting):
		return huma.Error409Conflict(err.Error())
	}
	return a.internal(ctx, "redirect", err)
}

// holdRedirect checks that message n may be redirected and, if so, stops the
// run from sending anything more: no turn is open (errTurnRunning), the
// harness said Hello or has not been launched yet (errHarnessStarting: a
// first launch that never said Hello would fail rather than resume), the run is not ending, and message n is
// queued and not yet with the harness. The caller must then call
// endForRedirect.
func (r *sessionRun) holdRedirect(n int) (ConversationMessage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, err := r.redirectableLocked(n)
	if err != nil {
		return ConversationMessage{}, err
	}
	r.closing, r.redirecting = true, true
	return m, nil
}

// checkRedirectable is holdRedirect's checks without holding anything: what
// a redirect to the choice the session already has must still pass.
func (r *sessionRun) checkRedirectable(n int) (ConversationMessage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.redirectableLocked(n)
}

// redirectableLocked is the request-level checks of a redirect of message n,
// which do not depend on the choice. r.mu must be held.
func (r *sessionRun) redirectableLocked(n int) (ConversationMessage, error) {
	if r.closing {
		return ConversationMessage{}, errSessionEnded
	}
	if r.interrupting != "" {
		return ConversationMessage{}, errSendNowBusy
	}
	idx := -1
	for i := range r.prompts {
		if r.prompts[i].n == n {
			idx = i
			break
		}
	}
	if idx < 0 {
		for _, m := range r.priorMessages {
			if m.N == n {
				return ConversationMessage{}, errMessageNotQueued
			}
		}
		return ConversationMessage{}, errNoSuchMessage
	}
	switch p := r.prompts[idx]; {
	case !p.queued:
		return ConversationMessage{}, errMessageNotQueued
	case p.sent, r.turnOpenLocked():
		// A sent message is a turn open, or about to be.
		return ConversationMessage{}, errTurnRunning
	case !r.helloed && !r.launchWaiting:
		// Waiting to launch (IMM-2438) is no harness starting: nothing runs
		// yet, so the move is free.
		return ConversationMessage{}, errHarnessStarting
	}
	return sessionMessageFromPrompt(r.prompts[idx].api()), nil
}

// endForRedirect ends the run between turns (holdRedirect was called).
func (r *sessionRun) endForRedirect() {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-r.redirectReq:
	default:
		close(r.redirectReq)
	}
}

// redirectNoop answers a redirect to the choice the session already
// has: nothing changes (so a repeat does not relaunch a harness), but it must
// pass the same request-level checks as a real one (the run's state, the
// message queued and the caller's to change, and for an own-only caller every
// queued message of the session theirs), so it answers 200 exactly where
// can_redirect is true and the choice would be accepted.
func (a *SessionAPI) redirectNoop(ctx context.Context, row sqlc.Session, n int) (ConversationMessage, error) {
	if r := a.runner.activeSession(uuidString(row.ID)); r != nil {
		if by, ok := r.messageSender(n); ok && !requestPatchable(ctx, by) {
			return ConversationMessage{}, errNoSuchMessageHTTP()
		}
		if err := a.checkQueuedOwn(ctx, r.id); err != nil {
			return ConversationMessage{}, err
		}
		m, err := r.checkRedirectable(n)
		if err != nil {
			return ConversationMessage{}, a.redirectError(ctx, err)
		}
		return m, nil
	}
	cur, err := a.q.GetSession(ctx, row.ID)
	if err != nil {
		return ConversationMessage{}, a.internal(ctx, "read session", err)
	}
	switch {
	case sessionResumable(cur.Status):
	case sessionInFlightStatus(cur.Status):
		return ConversationMessage{}, huma.Error409Conflict("the conversation's run is on another server, which owns its queue; try again there")
	default:
		return ConversationMessage{}, huma.Error409Conflict(errSessionEnded.Error())
	}
	msgs, err := a.q.ListSessionMessages(ctx, row.ID)
	if err != nil {
		return ConversationMessage{}, a.internal(ctx, "list session messages", err)
	}
	for i := range msgs {
		if int(msgs[i].N) != n {
			continue
		}
		switch {
		case !requestPatchable(ctx, msgs[i].CreatedBy):
		case !msgs[i].Queued:
			return ConversationMessage{}, huma.Error409Conflict(errMessageNotQueued.Error())
		default:
			if err := a.checkQueuedOwn(ctx, row.ID); err != nil {
				return ConversationMessage{}, err
			}
			return sessionMessageFromRow(msgs[i]), nil
		}
	}
	return ConversationMessage{}, errNoSuchMessageHTTP()
}

// checkQueuedOwn is the PatchOwn rule of a redirect: a caller who may change
// only its own requests may move the session only if every queued
// message of it is theirs (404, as for a request they may not reach).
func (a *SessionAPI) checkQueuedOwn(ctx context.Context, id pgtype.UUID) error {
	if !OwnOnly(ctx) {
		return nil
	}
	senders, err := a.q.ListQueuedMessageSenders(ctx, id)
	if err != nil {
		return a.internal(ctx, "list queued senders", err)
	}
	for _, by := range senders {
		if !requestPatchable(ctx, by) {
			return errNoSuchMessageHTTP()
		}
	}
	return nil
}
