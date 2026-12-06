package server

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// Sessions on a Claude subscription (IMM-2958, epic IMM-2955, login-only).
//
// A session may run on its starter's own Claude subscription instead of a
// provider (docs/subscriptions.md). The credential is never read here: the
// subscription's volume (claude-auth-<id>) is mounted into the pod, and Claude
// Code reads and refreshes the login in it. What this file decides is who may
// use it and what env the launch gets:
//
//   - only the owner chooses it (a create), and only while it is active; the
//     planner re-opens it on every launch and resume, so a subscription that
//     was signed out or deleted since refuses the launch with a message that
//     says so;
//   - the env has the volume's mount (CLAUDE_SECURESTORAGE_CONFIG_DIR),
//     HUDDLE_PROVIDER=subscription and HUDDLE_MODEL, and NEVER an API key, a
//     base URL or an OAuth token variable: each would take precedence over the
//     login, and there is no fallback to a key. They are stripped from the
//     whole env at launch (stripSubscriptionEnv) so a project secret cannot
//     bring one back, and the driver drops them from the pod's Secret again;
//   - only the owner resumes it, and other participants may message it only
//     after the owner opts the session in (session_subscription_shares).

// SubscriptionProviderName is the provider name a session on a subscription
// carries (sessions.provider_name), since it has no provider row.
const SubscriptionProviderName = "Claude subscription"

// KindClaudeSubscription is the synthetic provider kind of a launch on a
// subscription. It is not a stored provider kind: no row has it, so every
// kind-keyed rule (temperature, context window, egress, capability probing)
// treats it as having no entry.
const KindClaudeSubscription ProviderKind = "claude_subscription"

// SubscriptionHosts are the hosts the pinned CLI reaches on a launch on a
// subscription, read statically from the bundled CLI (0.3.322): the API
// (inference, profile and roles) and the OAuth token endpoint that refreshes
// the login (TOKEN_URL, platform.claude.com). Both sit in Anthropic's own
// range and resolve to a handful of addresses; a launch resolves them through
// LaunchEgress under its caps and passes them as ProviderEgress, so the
// project's internet toggle keeps its own meaning. Telemetry and the MCP proxy
// hosts are deliberately not here: their calls are dropped.
var SubscriptionHosts = []string{"api.anthropic.com", "platform.claude.com"}

// subscriptionHarnessProvider is HUDDLE_PROVIDER of a launch on a subscription.
const subscriptionHarnessProvider = "subscription"

// errSubscriptionsOff answers a launch on a subscription when this server has
// no subscription registry wired.
func errSubscriptionsOff() error {
	return huma.Error503ServiceUnavailable("Claude subscriptions are not available on this server")
}

// SubscriptionLauncher is what a launch needs of the subscription registry
// (ClaudeSubscriptionAPI): the owner-checked open, and the sign-out a failed
// refresh records.
type SubscriptionLauncher interface {
	// OpenSubscription is the volume of the owner's active subscription id
	// (ErrNoSubscription, ErrSubscriptionNotActive).
	OpenSubscription(ctx context.Context, ownerSubject, id string) (string, error)
	// MarkSignedOutSince records that the login no longer works, unless it was
	// signed in again after since; it says whether it marked.
	MarkSignedOutSince(ctx context.Context, ownerSubject, id string, since time.Time) (bool, error)
}

// WithSubscriptions has a launch on a subscription open it through s.
func (a *SessionAPI) WithSubscriptions(s SubscriptionLauncher) *SessionAPI {
	a.subscriptions = s
	a.runner.subscriptions = s
	return a
}

// subscriptionModel is a model a Claude subscription can run: a full model
// name or one of the CLI's aliases, with the optional [1m] suffix.
var subscriptionModel = regexp.MustCompile(`^(claude-[a-z0-9][a-z0-9.-]{0,150}|sonnet|opus|haiku|opusplan)(\[1m\])?$`)

// SubscriptionEnv is the harness env of a launch on a subscription: the volume
// as the CLI's credential store, the provider name and the model. It sets no
// API key, base URL or OAuth token, and a test pins that.
func SubscriptionEnv(model string) (map[string]string, error) {
	if model == "" {
		return nil, fmt.Errorf("%w: a Claude subscription", ErrLabNoModel)
	}
	if !subscriptionModel.MatchString(model) {
		return nil, fmt.Errorf("%w: %q is not a Claude model", ErrLabModelNotAllowed, model)
	}
	return map[string]string{
		"CLAUDE_SECURESTORAGE_CONFIG_DIR": runtime.AuthMountPath,
		"HUDDLE_MODEL":                    model,
		"HUDDLE_PROVIDER":                 subscriptionHarnessProvider,
	}, nil
}

// stripSubscriptionEnv removes from env every variable that would take
// precedence over the subscription's login (runtime.SubscriptionEnvWithheld).
// A project secret reaches env before the plan's own values, so the plan alone
// could not keep one out.
func stripSubscriptionEnv(env map[string]string) {
	for k := range env {
		if runtime.SubscriptionEnvWithheld(k) {
			delete(env, k)
		}
	}
}

// planSubscription is plan for a launch on a subscription: the harness kind,
// the model and the env, with a synthetic provider (no row, so no id) in place
// of a stored one. volume has already been opened for the owner.
func (l *HarnessPlanner) planSubscription(c LabConfig, subscription, owner string) (labPlan, error) {
	h, ok := l.harnesses[c.Harness]
	if !ok || (h.Image == "" && len(h.Command) == 0) {
		return labPlan{}, huma.Error422UnprocessableEntity("harness " + c.Harness + " is not set up on this server")
	}
	c.Model = strings.TrimSpace(c.Model)
	env, err := SubscriptionEnv(c.Model)
	if err != nil {
		return labPlan{}, labEnvError(err)
	}
	return labPlan{
		cfg: c, harness: h, env: env,
		provider:     sqlc.Provider{Name: SubscriptionProviderName, Kind: string(KindClaudeSubscription)},
		subscription: subscription, subscriptionOwner: owner,
	}, nil
}

// subscriptionPlan is the plan of a launch of harness on the owner's
// subscription id with model: the subscription opened for the owner (so
// another user's id is a 404 and a subscription that is not signed in is a
// 409 that says to sign in), then the planner's env. It is read afresh on
// every launch and resume.
func (a *SessionAPI) subscriptionPlan(ctx context.Context, harness, owner, id, model string) (labPlan, error) {
	if a.subscriptions == nil || a.planSubscription == nil {
		return labPlan{}, errSubscriptionsOff()
	}
	if owner == "" || strings.HasPrefix(owner, "token:") {
		// A project token has no subscription of its own to spend.
		return labPlan{}, errNoSuchSubscription()
	}
	if _, err := a.subscriptions.OpenSubscription(ctx, owner, id); err != nil {
		switch {
		case errors.Is(err, ErrNoSubscription):
			return labPlan{}, errNoSuchSubscription()
		case errors.Is(err, ErrSubscriptionNotActive):
			return labPlan{}, huma.Error409Conflict("the Claude subscription is not signed in: sign in again under Account, Subscriptions, then try again")
		}
		a.log.Warn("session: open the subscription failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return labPlan{}, huma.Error503ServiceUnavailable("the Claude subscription could not be opened, so the conversation was not started; try again")
	}
	return a.planSubscription(harness, id, owner, model)
}

// subscriptionAllowed is nil unless the project restricts its providers to a
// list that has no Anthropic provider in it: a subscription is Anthropic's,
// so a project that allows only other providers (a local model, say) does not
// admit it (409). A project with no restriction allows it, and the model check
// stays the Claude aliases (SubscriptionEnv). Read at every launch and resume.
func (a *SessionAPI) subscriptionAllowed(ctx context.Context, project sqlc.Project) error {
	if !project.RestrictProviders {
		return nil
	}
	rows, err := a.q.ListProvidersOfProject(ctx, project.ID)
	if err != nil {
		return a.internal(ctx, "list project providers", err)
	}
	choices, err := a.q.ListProviderChoices(ctx, project.OrganizationID)
	if err != nil {
		return a.internal(ctx, "list provider choices", err)
	}
	kinds := map[pgtype.UUID]string{}
	for _, c := range choices {
		kinds[c.ID] = c.Kind
	}
	for _, r := range rows {
		if r.ProjectID == project.ID && ProviderKind(kinds[r.ProviderID]) == KindAnthropicAPIKey {
			return nil
		}
	}
	return huma.Error409Conflict("this project only allows certain providers and none of them is Anthropic, so a conversation here cannot run on a Claude subscription: ask a project manager to allow an Anthropic provider")
}

// isSubscriptionSession reports whether row runs on a subscription: the column,
// and nothing else (the provider name is display text). A session whose
// subscription was deleted has the column NULL (ON DELETE SET NULL) and reads as
// one whose provider was deleted, which its resume says.
func isSubscriptionSession(row sqlc.Session) bool {
	return row.SubscriptionID.Valid
}

// errSubscriptionModelChange refuses a model or provider change of a
// conversation on a subscription.
func errSubscriptionModelChange() error {
	return huma.Error422UnprocessableEntity("a conversation on a Claude subscription keeps its subscription and model: start a new conversation to use another")
}

// errNotSubscriptionOwner refuses a launch of a conversation on a
// subscription by anyone but its owner.
func errNotSubscriptionOwner() error {
	return huma.Error403Forbidden("only the owner of the Claude subscription can resume this conversation")
}

// checkSubscriptionResume is nil unless row runs on a subscription that by
// may not resume it on: only the owner (the session's starter, who chose the
// subscription) resumes it. by empty is the server's own resume of queued
// messages, which sendable messages already passed the send gate to reach.
func checkSubscriptionResume(row sqlc.Session, by string) error {
	if !isSubscriptionSession(row) {
		return nil
	}
	if by != "" && by != row.CreatedBy && !strings.HasPrefix(by, subagentSubjectPrefix) {
		// A finished sub-agent's result (IMM-3096) resumes its parent on the
		// parent's own plan, as the sub-agent itself ran on it.
		return errNotSubscriptionOwner()
	}
	return nil
}

// checkSubscriptionSend is the participant gate: a message to a conversation
// on a subscription spends the owner's plan, so only the owner may send one
// unless the owner has opted the session in (session_subscription_shares).
func (a *SessionAPI) checkSubscriptionSend(ctx context.Context, row sqlc.Session, by string) error {
	if !isSubscriptionSession(row) || by == row.CreatedBy {
		return nil
	}
	if strings.HasPrefix(by, "token:") {
		// A share is for the owner's fellow participants, who are people. A
		// project token is not one, so it spends the owner's plan never, shared
		// or not.
		return huma.Error403Forbidden("a project token cannot message a conversation on a Claude subscription")
	}
	_, err := a.q.GetSessionSubscriptionShare(ctx, row.ID)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		return huma.Error403Forbidden("this conversation runs on its owner's Claude subscription: only the owner can message it unless they share it with participants")
	}
	return a.internal(ctx, "read the subscription share", err)
}

// SubscriptionShare is the answer of the subscription-share routes.
type SubscriptionShare struct {
	Shared bool `json:"shared" doc:"Whether other participants may message the conversation on the owner's subscription."`
}

// SubscriptionShareOutput is the response of PUT and DELETE
// .../conversations/{conversationID}/subscription-share.
type SubscriptionShareOutput struct{ Body SubscriptionShare }

// ownerOfSubscriptionSession reads the session and answers 403 unless the
// caller is the person who started it and it runs on a subscription: only the
// owner decides who spends their plan. A session on a provider is a 409.
func (a *SessionAPI) ownerOfSubscriptionSession(ctx context.Context, in *SessionInput) (sqlc.Session, error) {
	row, err := a.session(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return row, err
	}
	by, ok := actorFromContext(ctx)
	switch {
	case !ok:
		return row, huma.Error401Unauthorized("not signed in")
	case !isSubscriptionSession(row):
		return row, huma.Error409Conflict("the conversation does not run on a Claude subscription")
	case by != row.CreatedBy:
		return row, huma.Error403Forbidden("only the owner of the Claude subscription can share it")
	}
	return row, nil
}

// ShareSubscription is PUT .../conversations/{conversationID}/subscription-share
// (IMM-2958): the owner lets the conversation's participants message it,
// spending the owner's plan, until they undo it. Idempotent. Resuming stays the
// owner's alone.
func (a *SessionAPI) ShareSubscription(ctx context.Context, in *SessionInput) (*SubscriptionShareOutput, error) {
	row, err := a.ownerOfSubscriptionSession(ctx, in)
	if err != nil {
		return nil, err
	}
	by, _ := actorFromContext(ctx)
	if err := a.q.SetSessionSubscriptionShare(ctx, sqlc.SetSessionSubscriptionShareParams{SessionID: row.ID, SharedBy: by}); err != nil {
		return nil, a.internal(ctx, "share the subscription", err)
	}
	return &SubscriptionShareOutput{Body: SubscriptionShare{Shared: true}}, nil
}

// UnshareSubscription is DELETE .../subscription-share: the opt-in is removed.
// Idempotent.
func (a *SessionAPI) UnshareSubscription(ctx context.Context, in *SessionInput) (*SubscriptionShareOutput, error) {
	row, err := a.ownerOfSubscriptionSession(ctx, in)
	if err != nil {
		return nil, err
	}
	if err := a.q.DeleteSessionSubscriptionShare(ctx, row.ID); err != nil {
		return nil, a.internal(ctx, "unshare the subscription", err)
	}
	return &SubscriptionShareOutput{Body: SubscriptionShare{Shared: false}}, nil
}

// The notice codes of a conversation on a subscription.
const (
	// NoticeSubscriptionSignedOut: the login expired or was revoked, so the
	// subscription is marked signed out.
	NoticeSubscriptionSignedOut = "subscription_signed_out"
	// NoticeSubscriptionLimit: the plan's usage limit was reached.
	NoticeSubscriptionLimit = "subscription_limit"
)

// subscriptionAuthFailed reports whether a provider error says the login no
// longer works: the SDK's own authentication category (authentication_failed,
// authentication_error) or one of the CLI's specific messages. A bare 401 does
// not count, and neither does "/login" in the text: a tool's output or an
// ordinary error can say either without the login being gone.
func subscriptionAuthFailed(kind string, msg string) bool {
	if strings.HasPrefix(kind, "authentication_") {
		return true
	}
	m := strings.ToLower(msg)
	return strings.Contains(m, "oauth token has expired") || strings.Contains(m, "oauth token has been revoked") ||
		strings.Contains(m, "invalid authentication credentials")
}

var (
	// limitEpoch is the CLI's "...usage limit reached|<epoch seconds>".
	limitEpoch = regexp.MustCompile(`(?i)limit reached\s*\|\s*(\d{9,11})\b`)
	// limitResets is a spelled-out reset, "resets 3pm" or "resets at 3pm (UTC)".
	limitResets = regexp.MustCompile(`(?i)\bresets?\s+(?:at\s+)?([^.|\n]{1,40})`)
	// notPlanLimit marks a limit of the request, not of the plan: the model's
	// context window or output cap.
	notPlanLimit = regexp.MustCompile(`(?i)\b(context|output|max[_ ]tokens|token limit|prompt is too long|input length)\b`)
)

// subscriptionLimitHit reports whether a provider error says the plan's usage
// limit was reached, and when it resets if the error said (empty if not). A
// context or output limit is the request's, not the plan's, and is not one.
func subscriptionLimitHit(kind string, status int32, msg string) (hit bool, resets string) {
	if notPlanLimit.MatchString(msg) {
		return false, ""
	}
	m := strings.ToLower(msg)
	hit = kind == "rate_limit" || kind == "rate_limit_error" || status == 429 ||
		strings.Contains(m, "usage limit") || strings.Contains(m, "5-hour limit") || strings.Contains(m, "weekly limit") ||
		strings.Contains(m, "session limit")
	if !hit {
		return false, ""
	}
	if g := limitEpoch.FindStringSubmatch(msg); g != nil {
		if n, err := strconv.ParseInt(g[1], 10, 64); err == nil {
			return true, time.Unix(n, 0).UTC().Format("2006-01-02 15:04 MST")
		}
	}
	if g := limitResets.FindStringSubmatch(msg); g != nil {
		return true, strings.TrimSpace(g[1])
	}
	return true, ""
}

// subscriptionLimitText is the notice text of a plan limit.
func subscriptionLimitText(resets string) string {
	if resets == "" {
		return "Subscription limit reached. Try again later."
	}
	return "Subscription limit reached. It resets " + resets + "."
}

// noteSubscriptionError acts on a provider error of a run on a subscription
// (called with the run's mutex NOT held). A failed login marks the
// subscription signed out and tells the user to sign in again; a plan limit
// says so with its reset time when the error gave one. Each notice is raised
// once per run.
func (r *sessionRun) noteSubscriptionError(pe *harnessv1.ProviderError) {
	if r.subscription == "" || pe == nil {
		return
	}
	kind, status, msg := pe.GetKind(), pe.GetStatusCode(), pe.GetMessage()
	switch {
	case subscriptionAuthFailed(kind, msg):
		if !r.claimNote("signed_out") {
			return
		}
		s := r.c.subscriptions
		if s == nil {
			r.releaseNote("signed_out")
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// Not before the run began: a sign-in since then is a newer login
		// than the one this error is about.
		marked, err := s.MarkSignedOutSince(ctx, r.subscriptionOwner, r.subscription, r.started)
		if err != nil {
			// Nothing was marked, so a later error may try again.
			r.releaseNote("signed_out")
			if !errors.Is(err, ErrNoSubscription) {
				r.log.Warn("session: mark the subscription signed out failed", zap.Error(err))
			}
			return
		}
		if !marked {
			// Already signed out, or signed in again since this run began.
			return
		}
		r.notice(SessionNotice{Code: NoticeSubscriptionSignedOut, Text: "The Claude subscription's login has expired or been revoked. Sign in again under Account, Subscriptions."})
	default:
		if hit, resets := subscriptionLimitHit(kind, status, msg); hit && r.claimNote("limit") {
			r.notice(SessionNotice{Code: NoticeSubscriptionLimit, Text: r.scrub.text(subscriptionLimitText(resets))})
		}
	}
}

// claimNote reports true the first time it is called with key in this run (and
// again after releaseNote).
func (r *sessionRun) claimNote(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.subNoticed == nil {
		r.subNoticed = map[string]bool{}
	}
	if r.subNoticed[key] {
		return false
	}
	r.subNoticed[key] = true
	return true
}

// releaseNote undoes a claim whose action did not happen.
func (r *sessionRun) releaseNote(key string) {
	r.mu.Lock()
	delete(r.subNoticed, key)
	r.mu.Unlock()
}

// subscriptionUUID is the pgtype id of a plan's subscription, invalid when it
// has none.
func subscriptionUUID(p labPlan) pgtype.UUID {
	if p.subscription == "" {
		return pgtype.UUID{}
	}
	u, err := parseUUID(p.subscription)
	if err != nil {
		return pgtype.UUID{}
	}
	return u
}

// subscriptionChoice is the choice of a create that names a subscription: the
// subscription with a model, never with a provider (422), and the starter as
// its owner. The subscription id must be a uuid (404 otherwise, as an unknown
// id is, so a caller cannot tell the two apart).
func subscriptionChoice(providerID, model, subscriptionID, owner string) (sessionChoice, error) {
	if strings.TrimSpace(providerID) != "" {
		return sessionChoice{}, huma.Error422UnprocessableEntity("send provider_id or subscription_id, not both")
	}
	if _, err := parseUUID(subscriptionID); err != nil {
		return sessionChoice{}, errNoSuchSubscription()
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return sessionChoice{}, huma.Error422UnprocessableEntity("model is required with subscription_id")
	}
	return sessionChoice{subscription: strings.ToLower(subscriptionID), model: model, owner: owner}, nil
}
