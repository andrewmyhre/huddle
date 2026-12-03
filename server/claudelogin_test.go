package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

const (
	clOwner   = "300000000000000000001"
	clOther   = "300000000000000000002"
	clSub     = "5d0c7a1e-1c2b-4a52-8a43-aa1d2e7c9b77"
	clSubB    = "6e1d8b2f-2d3c-4b63-9b54-bb2e3f8dac88"
	clGood    = "GOODc0de-abcdef0123456789#GOODstate-0123456789"
	clURL     = "https://claude.com/cai/oauth/authorize?code=true&client_id=9d1c250a&state=st4te"
	clCodeHit = "GOODc0de-abcdef0123456789"
)

// fakeLoginStore is an owner-scoped subscription store: owners maps a
// subscription to its owner, and every call is recorded.
type fakeLoginStore struct {
	mu     sync.Mutex
	owners map[string]string
	calls  []string
}

func (s *fakeLoginStore) own(owner, id string) error {
	if s.owners[id] != owner {
		return ErrSubscriptionNotFound
	}
	return nil
}

func (s *fakeLoginStore) note(c string) {
	s.mu.Lock()
	s.calls = append(s.calls, c)
	s.mu.Unlock()
}

func (s *fakeLoginStore) CheckOwner(_ context.Context, owner, id string) error {
	return s.own(owner, id)
}
func (s *fakeLoginStore) MarkLoginStarted(_ context.Context, owner, id string) error {
	s.note("started " + id)
	return s.own(owner, id)
}
func (s *fakeLoginStore) MarkActive(_ context.Context, owner, id, email, org string) error {
	s.note("active " + id + " " + email + " " + org)
	return s.own(owner, id)
}
func (s *fakeLoginStore) MarkSignedOut(_ context.Context, owner, id string) error {
	s.note("signed_out " + id)
	return s.own(owner, id)
}
func (s *fakeLoginStore) MarkError(_ context.Context, owner, id, reason string) error {
	s.note("error " + id + " " + reason)
	return s.own(owner, id)
}

func (s *fakeLoginStore) LoginMarker(context.Context, string, string) (LoginMarker, error) {
	return LoginMarker{}, nil
}
func (s *fakeLoginStore) RestoreLoginMarker(_ context.Context, owner, id string, _, _ LoginMarker) error {
	s.note("restore " + id)
	return s.own(owner, id)
}

func (s *fakeLoginStore) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

// fakeLoginHarness plays the login harness over a LoginSession: it reports
// url (if any) at launch, signs in on the good code, fails on any other,
// and for a logout ends with logoutOK.
type fakeLoginHarness struct {
	spec     runtime.Spec
	url      string
	logoutOK bool
	// sendErr fails SendLoginCode; failReason replaces the wrong-code reason.
	sendErr    error
	failReason string

	mu      sync.Mutex
	events  chan *harnessv1.FromHarness
	done    chan struct{}
	ended   bool
	codes   []string
	stopped bool
}

func (h *fakeLoginHarness) Events() <-chan *harnessv1.FromHarness { return h.events }
func (h *fakeLoginHarness) Done() <-chan struct{}                 { return h.done }

func (h *fakeLoginHarness) end() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.ended {
		h.ended = true
		close(h.events)
		close(h.done)
	}
}

func (h *fakeLoginHarness) emit(m *harnessv1.FromHarness) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.ended {
		h.events <- m
	}
}

func (h *fakeLoginHarness) Stop(context.Context) error {
	h.mu.Lock()
	h.stopped = true
	h.mu.Unlock()
	h.end()
	return nil
}

func (h *fakeLoginHarness) SendLoginCode(_ context.Context, code string) error {
	if h.sendErr != nil {
		return h.sendErr
	}
	h.mu.Lock()
	h.codes = append(h.codes, code)
	h.mu.Unlock()
	go func() {
		r := &harnessv1.LoginResult{Success: true, AccountEmail: "owner@example.com", OrganizationName: "Owner Org"}
		if code != clGood {
			// As the real CLI could, the reason quotes the code; the harness
			// scrubs it, and so must the server.
			r = &harnessv1.LoginResult{Error: "Login failed: Invalid code " + code}
			if h.failReason != "" {
				r.Error = h.failReason
			}
		}
		h.emit(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_LoginResult{LoginResult: r}})
		h.end()
	}()
	return nil
}

type fakeLoginLauncher struct {
	mu       sync.Mutex
	url      string
	logoutOK bool
	err      error
	// sendErr and failReason are given to every harness launched.
	sendErr    error
	failReason string
	launched   []*fakeLoginHarness
	// onLaunch runs as the launch begins; instantFail makes the harness
	// report a failed result and end before LaunchLogin returns.
	onLaunch    func()
	instantFail bool
}

func (l *fakeLoginLauncher) LaunchLogin(_ context.Context, spec runtime.Spec) (LoginSession, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return nil, l.err
	}
	h := &fakeLoginHarness{spec: spec, url: l.url, logoutOK: l.logoutOK, sendErr: l.sendErr, failReason: l.failReason, events: make(chan *harnessv1.FromHarness, 8), done: make(chan struct{})}
	l.launched = append(l.launched, h)
	if l.onLaunch != nil {
		l.onLaunch()
	}
	if l.instantFail && spec.Login.Action == runtime.LoginActionLogin {
		h.emit(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_LoginResult{LoginResult: &harnessv1.LoginResult{Error: "boom"}}})
		h.end()
		return h, nil
	}
	go func() {
		if spec.Login.Action == runtime.LoginActionLogout {
			h.emit(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_LoginResult{LoginResult: &harnessv1.LoginResult{Success: h.logoutOK, Error: map[bool]string{false: "sign-out failed (exit 1)"}[h.logoutOK]}}})
			h.end()
			return
		}
		if h.url != "" {
			h.emit(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Heartbeat{}})
			h.emit(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_LoginUrl{LoginUrl: &harnessv1.LoginUrl{Url: h.url}}})
		}
	}()
	return h, nil
}

func (l *fakeLoginLauncher) last() *fakeLoginHarness {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.launched[len(l.launched)-1]
}

type loginRig struct {
	t        *testing.T
	api      *ClaudeLoginAPI
	store    *fakeLoginStore
	launcher *fakeLoginLauncher
	h        http.Handler
	logs     *lockedLog
	bodies   []string
	// users are the subjects that have a session; the default is clOwner and
	// clOther.
	users []string
}

func newLoginRig(t *testing.T) *loginRig {
	t.Helper()
	rig := &loginRig{
		t:        t,
		store:    &fakeLoginStore{owners: map[string]string{clSub: clOwner, clSubB: clOther}},
		launcher: &fakeLoginLauncher{url: clURL, logoutOK: true},
		logs:     &lockedLog{},
	}
	log := bufferLogger(rig.logs)
	rig.api = NewClaudeLoginAPI(rig.store, "registry/huddle-go-harness-claude:abc", log)
	rig.api.urlWait, rig.api.resultWait = 2*time.Second, 2*time.Second
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		// Bounded, so a run that never ends fails here rather than hanging.
		done := make(chan struct{})
		go func() { rig.api.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("a login run did not end with the server")
		}
	})
	rig.api.Start(ctx, rig.launcher)
	rig.h = rig.router(rig.api, log)
	return rig
}

func (rig *loginRig) router(a *ClaudeLoginAPI, log *zap.Logger) http.Handler {
	store := newMemStore()
	users := rig.users
	if users == nil {
		users = []string{clOwner, clOther}
	}
	for _, sub := range users {
		store.data[sessionFor(sub)] = map[string]string{sessionSub: sub, sessionName: "n", sessionEmail: sub + "@example.com", sessionAvatar: ""}
	}
	r := NewRouter("t", "0").WithAuth(store, nil).WithLog(log)
	for _, err := range []error{
		Register(r, op(http.MethodPost, MeSubscriptionLoginPath, Authenticated), a.StartLogin),
		Register(r, op(http.MethodPost, MeSubscriptionLoginCodePath, Authenticated), a.SubmitLoginCode),
		Register(r, op(http.MethodDelete, MeSubscriptionLoginPath, Authenticated), a.CancelLogin),
		Register(r, op(http.MethodPost, MeSubscriptionLogoutPath, Authenticated), a.Logout),
	} {
		if err != nil {
			rig.t.Fatal(err)
		}
	}
	return mustBuild(rig.t, r, log)
}

func clPath(p, id string) string { return strings.Replace(p, "{subscriptionID}", id, 1) }

func (rig *loginRig) do(as, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	switch {
	case strings.HasPrefix(as, "Bearer "):
		req.Header.Set("Authorization", as)
	case as != "":
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(as)})
	}
	rig.h.ServeHTTP(rec, req)
	rig.bodies = append(rig.bodies, rec.Body.String())
	return rec
}

func (rig *loginRig) start(as, id string) *httptest.ResponseRecorder {
	return rig.do(as, http.MethodPost, clPath(MeSubscriptionLoginPath, id), "")
}

func (rig *loginRig) code(as, id, code string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(map[string]string{"code": code})
	return rig.do(as, http.MethodPost, clPath(MeSubscriptionLoginCodePath, id), string(b))
}

// waitIdle waits until no run of id is registered.
func (rig *loginRig) waitIdle(id string) {
	rig.t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		rig.api.mu.Lock()
		_, busy := rig.api.runs[id]
		rig.api.mu.Unlock()
		if !busy {
			return
		}
	}
	rig.t.Fatalf("the run of %s never ended", id)
}

func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status %d, want %d: %s", rec.Code, want, rec.Body.String())
	}
}

// The relay end to end over the routes: start answers the URL the harness
// reported, the code reaches the harness whole, the subscription becomes
// active with the account, and the launch is a claude-login of the
// subscription's own volume with no env.
func TestClaudeLoginRelay(t *testing.T) {
	rig := newLoginRig(t)
	rec := rig.start(clOwner, clSub)
	wantStatus(t, rec, http.StatusOK)
	var started struct {
		URL       string    `json:"url"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil || started.URL != clURL {
		t.Fatalf("start answered %s (%v), want the URL", rec.Body.String(), err)
	}
	if d := time.Until(started.ExpiresAt); d < 9*time.Minute || d > 10*time.Minute {
		t.Errorf("expires_at is %v away, want about ten minutes", d)
	}
	h := rig.launcher.last()
	want := runtime.Spec{
		HarnessKind: LabHarnessClaude, Image: "registry/huddle-go-harness-claude:abc", LaunchKind: runtime.LaunchKindClaudeLogin,
		Login: &runtime.LoginSpec{SubscriptionID: clSub, AuthClaim: "claude-auth-" + clSub, Action: runtime.LoginActionLogin},
	}
	if h.spec.LaunchKind != want.LaunchKind || h.spec.Image != want.Image || h.spec.HarnessKind != want.HarnessKind || *h.spec.Login != *want.Login || len(h.spec.Env) != 0 || h.spec.ProjectID != "" {
		t.Fatalf("launched %+v (login %+v), want %+v (login %+v)", h.spec, h.spec.Login, want, want.Login)
	}

	rec = rig.code(clOwner, clSub, "  "+clGood+"\n")
	wantStatus(t, rec, http.StatusOK)
	var done SubscriptionLoginOutput
	_ = json.Unmarshal(rec.Body.Bytes(), &done.Body)
	if done.Body.Status != "active" || done.Body.AccountEmail != "owner@example.com" || done.Body.AccountOrg != "Owner Org" {
		t.Fatalf("code answered %s", rec.Body.String())
	}
	if h.codes == nil || len(h.codes) != 1 || h.codes[0] != clGood {
		t.Fatalf("the harness got codes %q, want the code trimmed, once", h.codes)
	}
	if got := rig.store.recorded(); strings.Join(got, "|") != "started "+clSub+"|active "+clSub+" owner@example.com Owner Org" {
		t.Errorf("store calls = %q", got)
	}
	rig.waitIdle(clSub)
	rig.noCodeAnywhere(clGood)
}

// noCodeAnywhere fails if any part of code is in a log line or an answer. The
// positive control is the outcome line every run logs.
func (rig *loginRig) noCodeAnywhere(code string) {
	rig.t.Helper()
	out := rig.logs.String()
	if !strings.Contains(out, "claude login ended") {
		rig.t.Fatalf("control: no outcome line in the log, so the capture is not working:\n%s", out)
	}
	all := out + strings.Join(rig.bodies, "\n")
	for _, p := range append([]string{code}, strings.Split(code, "#")...) {
		if strings.Contains(all, p) {
			rig.t.Fatalf("%q is in the log or an answer:\n%s", p, all)
		}
	}
}

// A wrong code fails the sign-in with the CLI's reason, never quoting the
// code, and marks the subscription error; a malformed code is refused
// before anything is relayed.
func TestClaudeLoginWrongCode(t *testing.T) {
	rig := newLoginRig(t)
	wantStatus(t, rig.start(clOwner, clSub), http.StatusOK)
	wantStatus(t, rig.code(clOwner, clSub, "no-hash-here"), http.StatusUnprocessableEntity)
	if h := rig.launcher.last(); len(h.codes) != 0 {
		t.Fatalf("a malformed code was relayed: %d", len(h.codes))
	}
	bad := "WRONGc0de-abcdefgh#WRONGstate-12345678"
	rec := rig.code(clOwner, clSub, bad)
	wantStatus(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), "the sign-in failed: Login failed: Invalid code [redacted]") {
		t.Fatalf("answer %s, want the reason with the code redacted", rec.Body.String())
	}
	rig.waitIdle(clSub)
	if got := rig.store.recorded(); len(got) != 2 || !strings.HasPrefix(got[1], "error "+clSub+" Login failed: Invalid code") {
		t.Errorf("store calls = %q", got)
	}
	rig.noCodeAnywhere(bad)
	// A second code for the same sign-in is not relayed: it has ended.
	wantStatus(t, rig.code(clOwner, clSub, clGood), http.StatusNotFound)
}

// Another user's subscription is 404 for every route, running or not, and
// a token of any kind is refused.
func TestClaudeLoginOwnership(t *testing.T) {
	rig := newLoginRig(t)
	wantStatus(t, rig.start(clOther, clSub), http.StatusNotFound)
	wantStatus(t, rig.do(clOther, http.MethodPost, clPath(MeSubscriptionLogoutPath, clSub), ""), http.StatusNotFound)
	if n := len(rig.launcher.launched); n != 0 {
		t.Fatalf("%d launches for another user's subscription", n)
	}
	wantStatus(t, rig.start(clOwner, clSub), http.StatusOK)
	// Running, it is still 404 to the other user, not 409.
	wantStatus(t, rig.start(clOther, clSub), http.StatusNotFound)
	wantStatus(t, rig.code(clOther, clSub, clGood), http.StatusNotFound)
	wantStatus(t, rig.do(clOther, http.MethodDelete, clPath(MeSubscriptionLoginPath, clSub), ""), http.StatusNotFound)
	if h := rig.launcher.last(); len(h.codes) != 0 || h.stopped {
		t.Fatalf("the other user reached the owner's sign-in: codes %d stopped %v", len(h.codes), h.stopped)
	}
	if rec := rig.start("Bearer hgp_sometoken", clSub); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
		t.Fatalf("a token got %d", rec.Code)
	}
	if rec := rig.start("", clSub); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous got %d", rec.Code)
	}
}

// A second login (or a logout) of a subscription while one runs is refused
// with 409 and launches nothing; the driver's own refusal (a pod still
// there) is 409 too. Another subscription of the same owner is not blocked.
func TestClaudeLoginOnePerSubscription(t *testing.T) {
	rig := newLoginRig(t)
	rig.store.owners[clSubB] = clOwner
	wantStatus(t, rig.start(clOwner, clSub), http.StatusOK)
	wantStatus(t, rig.start(clOwner, clSub), http.StatusConflict)
	wantStatus(t, rig.do(clOwner, http.MethodPost, clPath(MeSubscriptionLogoutPath, clSub), ""), http.StatusConflict)
	if n := len(rig.launcher.launched); n != 1 {
		t.Fatalf("%d launches, want 1", n)
	}
	wantStatus(t, rig.start(clOwner, clSubB), http.StatusOK)

	rig2 := newLoginRig(t)
	rig2.launcher.err = fmt.Errorf("kube: create pod harness-x: %w", runtime.ErrLoginBusy)
	wantStatus(t, rig2.start(clOwner, clSub), http.StatusConflict)
	rig2.launcher.err = errors.New("image pull")
	wantStatus(t, rig2.start(clOwner, clSub), http.StatusBadGateway)
	// A refused launch leaves no run behind.
	rig2.launcher.err = nil
	wantStatus(t, rig2.start(clOwner, clSub), http.StatusOK)
}

// DELETE cancels: the harness is stopped and the subscription records the
// cancel; a new sign-in may start at once.
func TestClaudeLoginCancel(t *testing.T) {
	rig := newLoginRig(t)
	wantStatus(t, rig.start(clOwner, clSub), http.StatusOK)
	h := rig.launcher.last()
	wantStatus(t, rig.do(clOwner, http.MethodDelete, clPath(MeSubscriptionLoginPath, clSub), ""), http.StatusNoContent)
	if !h.stopped {
		t.Fatal("cancel did not stop the harness")
	}
	rig.waitIdle(clSub)
	if got := rig.store.recorded(); strings.Join(got, "|") != "started "+clSub+"|error "+clSub+" the sign-in was cancelled" {
		t.Errorf("store calls = %q", got)
	}
	wantStatus(t, rig.do(clOwner, http.MethodDelete, clPath(MeSubscriptionLoginPath, clSub), ""), http.StatusNotFound)
	wantStatus(t, rig.start(clOwner, clSub), http.StatusOK)
}

// IMM-2960: the start is recorded BEFORE the launch, so a harness that fails
// before LaunchLogin even returns has its failure recorded after the start and
// not overwritten by a stale "started". Under the old order the calls read
// launch|started|error (or launch|error|started), not started|launch|error.
func TestClaudeLoginFastFailureKeepsError(t *testing.T) {
	rig := newLoginRig(t)
	rig.launcher.instantFail = true
	rig.launcher.onLaunch = func() { rig.store.note("launch") }
	wantStatus(t, rig.start(clOwner, clSub), http.StatusBadGateway)
	rig.waitIdle(clSub)
	if got := rig.store.recorded(); strings.Join(got, "|") != "started "+clSub+"|launch|error "+clSub+" boom" {
		t.Errorf("store calls = %q", got)
	}
}

// A launch that fails outright leaves the marker overwritten, not "started".
func TestClaudeLoginLaunchFailureClearsStarted(t *testing.T) {
	rig := newLoginRig(t)
	rig.launcher.err = errors.New("image pull")
	wantStatus(t, rig.start(clOwner, clSub), http.StatusBadGateway)
	if got := rig.store.recorded(); strings.Join(got, "|") != "started "+clSub+"|error "+clSub+" the sign-in could not be started" {
		t.Errorf("store calls = %q", got)
	}
}

// A sign-in nobody finishes is stopped at the cap and recorded as timed out,
// and the subscription is free again.
func TestClaudeLoginTimeout(t *testing.T) {
	rig := newLoginRig(t)
	rig.api.timeout = 150 * time.Millisecond
	wantStatus(t, rig.start(clOwner, clSub), http.StatusOK)
	h := rig.launcher.last()
	rig.waitIdle(clSub)
	if !h.stopped {
		t.Fatal("the harness was not stopped at the cap")
	}
	if got := rig.store.recorded(); strings.Join(got, "|") != "started "+clSub+"|error "+clSub+" the sign-in timed out" {
		t.Errorf("store calls = %q", got)
	}
	wantStatus(t, rig.code(clOwner, clSub, clGood), http.StatusNotFound)
}

// A URL the harness reports off a Claude host is not relayed: the start
// waits it out and cancels.
func TestClaudeLoginRefusesForeignURL(t *testing.T) {
	rig := newLoginRig(t)
	rig.api.urlWait = 150 * time.Millisecond
	rig.launcher.url = "https://claude.com.evil.example/cai/oauth/authorize?state=s"
	rec := rig.start(clOwner, clSub)
	wantStatus(t, rec, http.StatusGatewayTimeout)
	if strings.Contains(rec.Body.String(), "evil") {
		t.Fatalf("the foreign URL was served: %s", rec.Body.String())
	}
	if !rig.launcher.last().stopped {
		t.Fatal("the harness was not stopped")
	}
	for _, u := range []string{clURL, "https://claude.ai/oauth/authorize?state=s", "https://platform.claude.com/oauth/authorize?state=s"} {
		if !authorizeURLOK(u) {
			t.Errorf("authorizeURLOK(%q) = false", u)
		}
	}
	for _, u := range []string{"http://claude.com/cai/oauth/authorize", "https://evilclaude.com/oauth/authorize", "https://claude.com/cai/other", "https://u:p@claude.com/oauth/authorize", "::"} {
		if authorizeURLOK(u) {
			t.Errorf("authorizeURLOK(%q) = true", u)
		}
	}
}

// Sign-out runs a logout launch and marks the subscription signed_out; a
// failed one answers 502 and leaves the status alone.
func TestClaudeLogout(t *testing.T) {
	rig := newLoginRig(t)
	rec := rig.do(clOwner, http.MethodPost, clPath(MeSubscriptionLogoutPath, clSub), "")
	wantStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"status":"signed_out"`) {
		t.Fatalf("logout answered %s", rec.Body.String())
	}
	if l := rig.launcher.last().spec.Login; l.Action != runtime.LoginActionLogout || l.AuthClaim != "claude-auth-"+clSub {
		t.Fatalf("launched %+v", l)
	}
	rig.waitIdle(clSub)
	if got := rig.store.recorded(); strings.Join(got, "|") != "signed_out "+clSub {
		t.Errorf("store calls = %q", got)
	}
	rig.launcher.logoutOK = false
	rec = rig.do(clOwner, http.MethodPost, clPath(MeSubscriptionLogoutPath, clSub), "")
	wantStatus(t, rec, http.StatusBadGateway)
	rig.waitIdle(clSub)
	if got := rig.store.recorded(); len(got) != 1 {
		t.Errorf("a failed sign-out wrote %q", got[1:])
	}
}

// unavailableLoginStore answers ErrSubscriptionsUnavailable to everything.
type unavailableLoginStore struct{ fakeLoginStore }

func (*unavailableLoginStore) CheckOwner(context.Context, string, string) error {
	return ErrSubscriptionsUnavailable
}

// Before Start, and with the store unavailable, the routes answer 503.
func TestClaudeLoginUnavailable(t *testing.T) {
	rig := newLoginRig(t)
	cold := NewClaudeLoginAPI(rig.store, "img", nil)
	rig.h = rig.router(cold, zap.NewNop())
	wantStatus(t, rig.start(clOwner, clSub), http.StatusServiceUnavailable)

	unwired := NewClaudeLoginAPI(&unavailableLoginStore{}, "img", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	unwired.Start(ctx, rig.launcher)
	rig.h = rig.router(unwired, zap.NewNop())
	wantStatus(t, rig.start(clOwner, clSub), http.StatusServiceUnavailable)
	wantStatus(t, rig.do(clOwner, http.MethodPost, clPath(MeSubscriptionLogoutPath, clSub), ""), http.StatusServiceUnavailable)
}

// A code the API cannot relay ends the sign-in at once (IMM-2961 review):
// the harness is stopped, the failure is recorded, the answer says to start
// again, and a new sign-in may start straight away.
func TestClaudeLoginRelayFailureEndsTheRun(t *testing.T) {
	rig := newLoginRig(t)
	rig.launcher.sendErr = errors.New("hub: no live stream")
	wantStatus(t, rig.start(clOwner, clSub), http.StatusOK)
	h := rig.launcher.last()
	rec := rig.code(clOwner, clSub, clGood)
	wantStatus(t, rec, http.StatusBadGateway)
	if !strings.Contains(rec.Body.String(), "start a new sign-in") {
		t.Fatalf("answer %s, want it to say to start again", rec.Body.String())
	}
	if !h.stopped {
		t.Fatal("the harness was not stopped")
	}
	rig.api.mu.Lock()
	_, busy := rig.api.runs[clSub]
	rig.api.mu.Unlock()
	if busy {
		t.Fatal("the run is still registered when the answer comes")
	}
	if got := rig.store.recorded(); strings.Join(got, "|") != "started "+clSub+"|error "+clSub+" the code could not be relayed to the sign-in" {
		t.Errorf("store calls = %q", got)
	}
	rig.launcher.sendErr = nil
	wantStatus(t, rig.start(clOwner, clSub), http.StatusOK)
	rig.noCodeAnywhere(clGood)
}

// The failure reason is capped at 300 characters after the code is
// scrubbed, in the answer and in what is stored.
func TestClaudeLoginCapsTheReason(t *testing.T) {
	rig := newLoginRig(t)
	rig.launcher.failReason = "Login failed: " + strings.Repeat("x", 1000)
	wantStatus(t, rig.start(clOwner, clSub), http.StatusOK)
	rec := rig.code(clOwner, clSub, "WRONGc0de-abcdefgh#WRONGstate-12345678")
	wantStatus(t, rec, http.StatusUnprocessableEntity)
	rig.waitIdle(clSub)
	got := rig.store.recorded()
	if len(got) != 2 {
		t.Fatalf("store calls = %d", len(got))
	}
	reason := strings.TrimPrefix(got[1], "error "+clSub+" ")
	if n := len([]rune(reason)); n != maxReason || !strings.HasPrefix(reason, "Login failed: xxx") || !strings.HasSuffix(reason, "\u2026") {
		t.Fatalf("stored reason has %d runes (%q...), want %d ending in an ellipsis", n, reason[:20], maxReason)
	}
	if !strings.Contains(rec.Body.String(), reason) || strings.Contains(rec.Body.String(), strings.Repeat("x", maxReason)) {
		t.Fatalf("answer %s, want the capped reason", rec.Body.String()[:120])
	}
	if c := capReason("short"); c != "short" {
		t.Errorf("capReason(short) = %q", c)
	}
}
