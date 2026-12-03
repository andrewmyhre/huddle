package server

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5/pgtype"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/volumes"
)

// The Claude login relay (IMM-2961, epic IMM-2955, spike IMM-2962). A user
// signs one of their Claude subscriptions in through Claude Code's own
// `claude auth login --claudeai`, which runs in a short-lived claude-login
// pod (harness/runtime/kube/login.go) whose secure storage is the
// subscription's volume. Huddle never sees or stores the credential: the CLI
// writes it, and refreshes it, in that volume. The routes only relay:
//
//   - POST .../login starts the pod and answers with the authorize URL once
//     the CLI has printed it;
//   - POST .../login/code relays the code#state the callback page showed to
//     the CLI's stdin and answers with the outcome. The code is never logged,
//     stored or echoed;
//   - DELETE .../login cancels a sign-in;
//   - POST .../logout runs `claude auth logout` against the volume.
//
// Authorization is ownership, as for personal MCP servers
// (personalmcpservers.go): Authenticated routes (no token of any kind) keyed
// by the session's own subject, and another user's subscription is the same
// 404 as a missing one, for an Admin too. One login or logout runs per
// subscription at a time: the registry here refuses a second in this process,
// and the driver refuses one whose pod still exists (runtime.ErrLoginBusy).
//
// The store is the subscription registry (IMM-2956), reached through
// ClaudeSubscriptionLogins (claudesubscriptionlogins.go); the volume is
// volumes.ClaudeAuthVolumeName.

// The login routes' paths.
const (
	MeSubscriptionLoginPath     = MePath + "/subscriptions/{subscriptionID}/login"
	MeSubscriptionLoginCodePath = MeSubscriptionLoginPath + "/code"
	MeSubscriptionLogoutPath    = MePath + "/subscriptions/{subscriptionID}/logout"
)

// ErrSubscriptionNotFound is what a SubscriptionLoginStore answers for a
// subscription the owner does not have.
var ErrSubscriptionNotFound = errors.New("subscription not found")

// ErrSubscriptionsUnavailable is what a SubscriptionLoginStore answers when
// subscriptions cannot be used at all (the routes then answer 503).
var ErrSubscriptionsUnavailable = errors.New("subscriptions are not available yet")

// SubscriptionLoginStore is what the login routes need of the subscription
// registry (IMM-2956). Every method is keyed by the owner's subject and
// answers ErrSubscriptionNotFound for a subscription that owner does not
// have.
type SubscriptionLoginStore interface {
	// CheckOwner answers nil when owner has subscription id.
	CheckOwner(ctx context.Context, owner, id string) error
	// MarkLoginStarted records that a sign-in started. A first sign-in
	// moves the subscription to pending_login; a re-login of an active
	// subscription keeps it active (its credential still works) and only
	// records the attempt.
	MarkLoginStarted(ctx context.Context, owner, id string) error
	// MarkActive records a successful sign-in: status active, the account
	// the login reported (either may be empty) and last_login_at.
	MarkActive(ctx context.Context, owner, id, email, org string) error
	// MarkSignedOut sets status signed_out.
	MarkSignedOut(ctx context.Context, owner, id string) error
	// MarkError records a failed or cancelled sign-in with a short reason
	// for the user. A first sign-in moves pending_login to error; a failed
	// re-login keeps an active subscription active and records the error
	// beside it. The relay calls the same methods either way: which status
	// results is the store's rule (IMM-2956), not the relay's.
	MarkError(ctx context.Context, owner, id, reason string) error
	// LoginMarker reads the status and attempt timestamps MarkLoginStarted
	// rewrites.
	LoginMarker(ctx context.Context, owner, id string) (LoginMarker, error)
	// RestoreLoginMarker puts the row back to prior, but only while it still
	// holds the marker written, so a login that really started meanwhile is
	// kept (IMM-2960).
	RestoreLoginMarker(ctx context.Context, owner, id string, prior, written LoginMarker) error
}

// LoginMarker is the part of a subscription row a sign-in start rewrites.
type LoginMarker struct {
	Status    string
	StartedAt pgtype.Timestamptz
	ErrorAt   pgtype.Timestamptz
}

// LoginSession is the part of a hub session a login uses. *hub.Session
// satisfies it.
type LoginSession interface {
	Events() <-chan *harnessv1.FromHarness
	Done() <-chan struct{}
	Stop(ctx context.Context) error
	SendLoginCode(ctx context.Context, code string) error
}

// LoginLauncher starts a claude-login launch.
type LoginLauncher interface {
	LaunchLogin(ctx context.Context, spec runtime.Spec) (LoginSession, error)
}

// HubLoginLauncher launches logins through h.
func HubLoginLauncher(h *hub.Hub) LoginLauncher { return hubLauncher{h} }

func (l hubLauncher) LaunchLogin(ctx context.Context, spec runtime.Spec) (LoginSession, error) {
	s, err := l.h.Launch(ctx, spec)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// loginCodeShape is the code#state the callback page shows.
var loginCodeShape = regexp.MustCompile(`^[A-Za-z0-9._~-]+#[A-Za-z0-9._~-]+$`)

// maxLoginCode bounds a pasted code.
const maxLoginCode = 4096

// authorizeHosts are the hosts a relayed authorize URL may be on.
var authorizeHosts = []string{"claude.com", "claude.ai"}

// authorizeURLOK checks the URL a harness reported, as the harness does
// before it sends one: https, a Claude host, an OAuth authorize path.
func authorizeURLOK(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || !strings.HasSuffix(u.Path, "/oauth/authorize") {
		return false
	}
	h := u.Hostname()
	for _, a := range authorizeHosts {
		if h == a || strings.HasSuffix(h, "."+a) {
			return true
		}
	}
	return false
}

// loginRun is one login or logout in flight.
type loginRun struct {
	owner, id, action string
	started           time.Time
	sess              LoginSession

	mu       sync.Mutex
	url      string
	urlReady chan struct{} // closed once url is set
	codeSent bool
	// code is the relayed code, kept only until the run ends so a failure
	// reason that quotes it can be scrubbed before it is logged or stored.
	code      string
	cancelled bool
	// abort is the reason the API ended the run itself (a code it could
	// not relay); it wins over the cancel and timeout reasons.
	abort  string
	result *harnessv1.LoginResult
	// outcome is set before finished closes.
	outcome  loginOutcome
	finished chan struct{}
}

type loginOutcome struct {
	success    bool
	reason     string
	email, org string
}

// ClaudeLoginAPI serves the login relay routes.
type ClaudeLoginAPI struct {
	store SubscriptionLoginStore
	image string
	log   *zap.Logger

	// timeout caps a run (runtime.LoginTimeout); urlWait bounds how long a
	// start waits for the URL (the pod has to start); resultWait how long a
	// code or a logout waits for the outcome.
	timeout, urlWait, resultWait time.Duration

	mu       sync.Mutex
	ctx      context.Context
	launcher LoginLauncher
	runs     map[string]*loginRun
	wg       sync.WaitGroup
}

// NewClaudeLoginAPI returns the login relay over store, launching image (the
// Claude harness image).
func NewClaudeLoginAPI(store SubscriptionLoginStore, image string, log *zap.Logger) *ClaudeLoginAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &ClaudeLoginAPI{
		store: store, image: image, log: log.With(zap.String("scope", logging.ScopeAPI)),
		timeout: runtime.LoginTimeout, urlWait: 3 * time.Minute, resultWait: 90 * time.Second,
		runs: map[string]*loginRun{},
	}
}

// Start gives the API its launcher and the context its runs live in; until
// then every route answers 503. The runs stop when ctx ends; Wait waits for
// their status writes.
func (a *ClaudeLoginAPI) Start(ctx context.Context, l LoginLauncher) {
	a.mu.Lock()
	a.ctx, a.launcher = ctx, l
	a.mu.Unlock()
}

// Wait waits for every run's goroutine to finish.
func (a *ClaudeLoginAPI) Wait() { a.wg.Wait() }

func (a *ClaudeLoginAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the subscription store failed; try again")
}

// storeErr maps a store error to the answer.
func (a *ClaudeLoginAPI) storeErr(ctx context.Context, what string, err error) error {
	switch {
	case errors.Is(err, ErrSubscriptionNotFound):
		return huma.Error404NotFound("no such subscription")
	case errors.Is(err, ErrSubscriptionsUnavailable):
		return huma.Error503ServiceUnavailable("subscriptions are not available yet")
	}
	return a.internal(ctx, what, err)
}

func loginCaller(ctx context.Context) (string, error) {
	s, ok := SessionFromContext(ctx)
	if !ok || s.UserID == "" {
		return "", huma.Error403Forbidden("only a signed-in user has subscriptions")
	}
	return s.UserID, nil
}

// SubscriptionLoginInput names one of the caller's subscriptions.
type SubscriptionLoginInput struct {
	SubscriptionID string `path:"subscriptionID" format:"uuid" doc:"The subscription's id."`
}

// SubscriptionLoginCodeInput is the request of POST .../login/code.
type SubscriptionLoginCodeInput struct {
	SubscriptionID string `path:"subscriptionID" format:"uuid" doc:"The subscription's id."`
	Body           struct {
		Code string `json:"code" maxLength:"8192" doc:"The code#state the sign-in page showed after the user signed in. Write-only: it is relayed to the sign-in and never logged, stored or returned."`
	}
}

// SubscriptionLoginStartOutput is the answer of POST .../login.
type SubscriptionLoginStartOutput struct {
	Body struct {
		URL       string    `json:"url" doc:"The address to open in a browser to sign in to Claude. After signing in, the page shows a code to paste back with POST .../login/code."`
		ExpiresAt time.Time `json:"expires_at" doc:"When the sign-in is given up if no code has come."`
	}
}

// SubscriptionLoginOutput is the answer of POST .../login/code and
// POST .../logout.
type SubscriptionLoginOutput struct {
	Body struct {
		Status       string `json:"status" enum:"active,signed_out" doc:"The subscription's status now: active after a sign-in, signed_out after a sign-out."`
		AccountEmail string `json:"account_email" doc:"The signed-in account's email, as Claude Code reported it; empty after a sign-out or when it did not say."`
		AccountOrg   string `json:"account_org" doc:"The signed-in account's organization, as Claude Code reported it; empty after a sign-out or when it did not say."`
	}
}

// begin checks ownership, refuses a second run of the same subscription,
// and launches. It returns the run with the registry slot held.
func (a *ClaudeLoginAPI) begin(ctx context.Context, owner, id, action string) (*loginRun, error) {
	a.mu.Lock()
	launcher, base := a.launcher, a.ctx
	a.mu.Unlock()
	if launcher == nil || base == nil {
		return nil, huma.Error503ServiceUnavailable("sign-in is not available yet; try again")
	}
	// Ownership first, so a busy subscription of another user is a 404 too.
	if err := a.store.CheckOwner(ctx, owner, id); err != nil {
		return nil, a.storeErr(ctx, "check subscription owner", err)
	}
	run := &loginRun{owner: owner, id: id, action: action, started: time.Now(), urlReady: make(chan struct{}), finished: make(chan struct{})}
	a.mu.Lock()
	if _, busy := a.runs[id]; busy {
		a.mu.Unlock()
		return nil, huma.Error409Conflict("a sign-in or sign-out of this subscription is already running")
	}
	a.runs[id] = run
	a.mu.Unlock()
	release := func() {
		a.mu.Lock()
		if a.runs[id] == run {
			delete(a.runs, id)
		}
		a.mu.Unlock()
	}
	// Record the start BEFORE the launch: a very fast failure is recorded by
	// the watcher as soon as it runs, and a start marked after that would
	// overwrite the failure with a stale "started".
	var prior, written LoginMarker
	var haveMarks bool
	if action == runtime.LoginActionLogin {
		var perr, werr error
		prior, perr = a.store.LoginMarker(ctx, owner, id)
		if err := a.store.MarkLoginStarted(ctx, owner, id); err != nil {
			a.log.Warn("mark claude login started failed", zap.String("subscription", id), zap.Error(err))
		} else {
			written, werr = a.store.LoginMarker(ctx, owner, id)
			haveMarks = perr == nil && werr == nil
		}
	}
	// The run outlives the request: its context is the server's, capped.
	runCtx, cancel := context.WithTimeout(base, a.timeout)
	sess, err := launcher.LaunchLogin(runCtx, runtime.Spec{
		HarnessKind: LabHarnessClaude,
		Image:       a.image,
		LaunchKind:  runtime.LaunchKindClaudeLogin,
		Login:       &runtime.LoginSpec{SubscriptionID: id, AuthClaim: volumes.ClaudeAuthVolumeName(id), Action: action},
	})
	if err != nil {
		cancel()
		release()
		switch {
		case action != runtime.LoginActionLogin:
		case errors.Is(err, runtime.ErrLoginBusy):
			// Busy is also reported for a pod still terminating, with no
			// login running, so the start was not real: put the row back as
			// it was (conditional on our marker, so a login that really
			// started meanwhile is kept).
			if haveMarks {
				if rerr := a.store.RestoreLoginMarker(context.WithoutCancel(ctx), owner, id, prior, written); rerr != nil {
					a.log.Warn("restore claude login marker failed", zap.String("subscription", id), zap.Error(rerr))
				}
			}
		default:
			// Nothing is running: overwrite the marker so the subscription
			// does not look signing in.
			if merr := a.store.MarkError(context.WithoutCancel(ctx), owner, id, "the sign-in could not be started"); merr != nil {
				a.log.Warn("clear claude login started marker failed", zap.String("subscription", id), zap.Error(merr))
			}
		}
		if errors.Is(err, runtime.ErrLoginBusy) {
			return nil, huma.Error409Conflict("a sign-in or sign-out of this subscription is still running; try again shortly")
		}
		a.log.Warn("claude login launch failed", zap.String("subscription", id), zap.String("action", action), zap.Error(err))
		return nil, huma.Error502BadGateway("the sign-in could not be started; try again")
	}
	run.sess = sess
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer cancel()
		defer release()
		a.watch(runCtx, run)
	}()
	return run, nil
}

// watch follows a run until its harness ends or the cap passes, then writes
// the subscription's status. Only kinds and outcomes are logged.
func (a *ClaudeLoginAPI) watch(ctx context.Context, run *loginRun) {
	events := run.sess.Events()
	stop := func() {
		sctx, c := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer c()
		_ = run.sess.Stop(sctx)
	}
loop:
	for {
		select {
		case m, ok := <-events:
			if !ok {
				break loop
			}
			switch {
			case m.GetLoginUrl() != nil:
				u := m.GetLoginUrl().GetUrl()
				run.mu.Lock()
				if run.url == "" && authorizeURLOK(u) {
					run.url = u
					close(run.urlReady)
				}
				run.mu.Unlock()
			case m.GetLoginResult() != nil:
				run.mu.Lock()
				run.result = m.GetLoginResult()
				run.mu.Unlock()
			}
		case <-ctx.Done():
			// The cap passed (or the server is stopping): end the pod.
			stop()
			break loop
		}
	}
	// Events has closed or the cap passed; make sure the pod is gone.
	select {
	case <-run.sess.Done():
	default:
		stop()
	}
	run.mu.Lock()
	res, cancelled, abort := run.result, run.cancelled, run.abort
	run.mu.Unlock()
	var out loginOutcome
	switch {
	case res != nil && res.GetSuccess():
		out = loginOutcome{success: true, email: res.GetAccountEmail(), org: res.GetOrganizationName()}
	case abort != "":
		out = loginOutcome{reason: abort}
	case cancelled:
		out = loginOutcome{reason: "the sign-in was cancelled"}
	case res != nil:
		run.mu.Lock()
		out = loginOutcome{reason: capReason(scrubCode(res.GetError(), run.code))}
		run.mu.Unlock()
		if out.reason == "" {
			out.reason = "the sign-in failed"
		}
	case ctx.Err() != nil:
		out = loginOutcome{reason: "the sign-in timed out"}
	default:
		out = loginOutcome{reason: "the sign-in ended without a result"}
	}
	a.record(context.WithoutCancel(ctx), run, out)
	run.mu.Lock()
	run.outcome = out
	run.code = ""
	run.mu.Unlock()
	close(run.finished)
}

// record writes the run's outcome to the subscription.
func (a *ClaudeLoginAPI) record(ctx context.Context, run *loginRun, out loginOutcome) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var err error
	switch {
	case out.success && run.action == runtime.LoginActionLogout:
		err = a.store.MarkSignedOut(ctx, run.owner, run.id)
	case out.success:
		err = a.store.MarkActive(ctx, run.owner, run.id, out.email, out.org)
	case run.action == runtime.LoginActionLogout:
		// A failed sign-out leaves the login as it was: the credential may
		// still be in the volume.
		a.log.Warn("claude logout failed", zap.String("subscription", run.id), zap.String("reason", out.reason))
		return
	default:
		err = a.store.MarkError(ctx, run.owner, run.id, out.reason)
	}
	a.log.Info("claude login ended", zap.String("subscription", run.id), zap.String("action", run.action),
		zap.Bool("success", out.success), zap.String("reason", out.reason), zap.Duration("took", time.Since(run.started)))
	if err != nil {
		a.log.Warn("record claude login outcome failed", zap.String("subscription", run.id), zap.Error(err))
	}
}

// ownRun is the caller's running login of id, or nil.
func (a *ClaudeLoginAPI) ownRun(owner, id string) *loginRun {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r := a.runs[id]; r != nil && r.owner == owner {
		return r
	}
	return nil
}

// StartLogin is POST /api/v1/me/subscriptions/{subscriptionID}/login.
func (a *ClaudeLoginAPI) StartLogin(ctx context.Context, in *SubscriptionLoginInput) (*SubscriptionLoginStartOutput, error) {
	owner, err := loginCaller(ctx)
	if err != nil {
		return nil, err
	}
	run, err := a.begin(ctx, owner, in.SubscriptionID, runtime.LoginActionLogin)
	if err != nil {
		return nil, err
	}
	wait := time.NewTimer(a.urlWait)
	defer wait.Stop()
	select {
	case <-run.urlReady:
	case <-run.finished:
		run.mu.Lock()
		reason := run.outcome.reason
		run.mu.Unlock()
		return nil, huma.Error502BadGateway("the sign-in ended before it gave an address: " + reason)
	case <-wait.C:
		a.cancelRun(run)
		return nil, huma.Error504GatewayTimeout("the sign-in did not start in time; try again")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	out := &SubscriptionLoginStartOutput{}
	run.mu.Lock()
	out.Body.URL = run.url
	run.mu.Unlock()
	out.Body.ExpiresAt = run.started.Add(a.timeout).UTC()
	return out, nil
}

// SubmitLoginCode is POST /api/v1/me/subscriptions/{subscriptionID}/login/code.
// The code is relayed and forgotten: nothing here logs, stores or returns it.
func (a *ClaudeLoginAPI) SubmitLoginCode(ctx context.Context, in *SubscriptionLoginCodeInput) (*SubscriptionLoginOutput, error) {
	owner, err := loginCaller(ctx)
	if err != nil {
		return nil, err
	}
	code := strings.TrimSpace(in.Body.Code)
	run := a.ownRun(owner, in.SubscriptionID)
	if run == nil || run.action != runtime.LoginActionLogin {
		return nil, huma.Error404NotFound("no sign-in of this subscription is running; start one")
	}
	if len(code) > maxLoginCode || !loginCodeShape.MatchString(code) {
		return nil, huma.Error422UnprocessableEntity("that is not a sign-in code: paste the whole code the page showed, which has a # in it")
	}
	run.mu.Lock()
	ready := run.url != ""
	already := run.codeSent
	if ready && !already {
		run.codeSent = true
		run.code = code
	}
	run.mu.Unlock()
	switch {
	case !ready:
		return nil, huma.Error409Conflict("the sign-in has no address yet")
	case already:
		return nil, huma.Error409Conflict("a code was already sent for this sign-in; start a new one to try again")
	}
	if err := run.sess.SendLoginCode(ctx, code); err != nil {
		// The sign-in cannot finish now: end it, so the pod goes and the
		// subscription is free for a new one at once.
		a.log.Warn("relay claude login code failed", zap.String("subscription", run.id), zap.Error(err))
		run.mu.Lock()
		run.abort = "the code could not be relayed to the sign-in"
		run.mu.Unlock()
		a.cancelRun(run)
		select {
		case <-run.finished:
		case <-time.After(30 * time.Second):
		}
		return nil, huma.Error502BadGateway("the code could not be relayed to the sign-in, so it was ended; start a new sign-in")
	}
	wait := time.NewTimer(a.resultWait)
	defer wait.Stop()
	select {
	case <-run.finished:
	case <-wait.C:
		return nil, huma.Error504GatewayTimeout("the sign-in has not finished; check the subscription's status shortly")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	run.mu.Lock()
	o := run.outcome
	run.mu.Unlock()
	if !o.success {
		return nil, huma.Error422UnprocessableEntity("the sign-in failed: " + scrubCode(o.reason, code))
	}
	out := &SubscriptionLoginOutput{}
	out.Body.Status, out.Body.AccountEmail, out.Body.AccountOrg = "active", o.email, o.org
	return out, nil
}

// scrubCode removes the code and its two halves from s, should a reason
// ever quote it (the harness already scrubs).
func scrubCode(s, code string) string {
	if code == "" {
		return s
	}
	parts := append([]string{code}, strings.Split(code, "#")...)
	for _, p := range parts {
		if len(p) >= 8 {
			s = strings.ReplaceAll(s, p, "[redacted]")
		}
	}
	return s
}

// maxReason caps the failure reason a run records and answers with, after
// the code is scrubbed from it: it comes from the CLI's output.
const maxReason = 300

// capReason cuts s to maxReason runes, marking the cut.
func capReason(s string) string {
	r := []rune(s)
	if len(r) <= maxReason {
		return s
	}
	return string(r[:maxReason-1]) + "\u2026"
}

// cancelRun marks run cancelled and ends its pod; the watcher records it.
func (a *ClaudeLoginAPI) cancelRun(run *loginRun) {
	run.mu.Lock()
	run.cancelled = true
	run.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = run.sess.Stop(ctx)
}

// CancelLogin is DELETE /api/v1/me/subscriptions/{subscriptionID}/login.
func (a *ClaudeLoginAPI) CancelLogin(ctx context.Context, in *SubscriptionLoginInput) (*struct{}, error) {
	owner, err := loginCaller(ctx)
	if err != nil {
		return nil, err
	}
	run := a.ownRun(owner, in.SubscriptionID)
	if run == nil || run.action != runtime.LoginActionLogin {
		return nil, huma.Error404NotFound("no sign-in of this subscription is running")
	}
	a.cancelRun(run)
	select {
	case <-run.finished:
	case <-time.After(30 * time.Second):
	case <-ctx.Done():
	}
	return nil, nil
}

// Logout is POST /api/v1/me/subscriptions/{subscriptionID}/logout: it runs
// `claude auth logout` against the subscription's volume, which removes the
// credential (and tells Anthropic, best effort).
func (a *ClaudeLoginAPI) Logout(ctx context.Context, in *SubscriptionLoginInput) (*SubscriptionLoginOutput, error) {
	owner, err := loginCaller(ctx)
	if err != nil {
		return nil, err
	}
	run, err := a.begin(ctx, owner, in.SubscriptionID, runtime.LoginActionLogout)
	if err != nil {
		return nil, err
	}
	// The pod has to start, then the CLI answers at once.
	wait := time.NewTimer(a.urlWait)
	defer wait.Stop()
	select {
	case <-run.finished:
	case <-wait.C:
		a.cancelRun(run)
		return nil, huma.Error504GatewayTimeout("the sign-out did not finish in time; try again")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	run.mu.Lock()
	o := run.outcome
	run.mu.Unlock()
	if !o.success {
		return nil, huma.Error502BadGateway("the sign-out failed: " + o.reason)
	}
	out := &SubscriptionLoginOutput{}
	out.Body.Status = "signed_out"
	return out, nil
}
