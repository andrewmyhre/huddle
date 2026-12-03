package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/settings"
)

// signInLines returns the rbac lines the sign-in gate logged into buf.
func signInLines(t *testing.T, buf interface{ String() string }) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, e := range rbacLines(t, buf) {
		if e["object"] == signInObject {
			out = append(out, e)
		}
	}
	return out
}

// assertRefused checks a refused callback: the status, a body that names
// nobody and gives no reason, the state and session cookies cleared, the
// browser's earlier session ended, no new session in the store, and one
// rbac deny line for sub.
func assertRefused(t *testing.T, rig *signInRig, rec *httptest.ResponseRecorder, status int, sub string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("callback = %d, want %d: %s", rec.Code, status, rec.Body)
	}
	body := rec.Body.String()
	for _, leak := range []string{sub, "robin@example.com", "Robin Vale", "binding", "role"} {
		if strings.Contains(body, leak) {
			t.Fatalf("refusal body leaks %q: %s", leak, body)
		}
	}
	if c := cookieNamed(rec, SessionCookie); c == nil || c.MaxAge >= 0 || c.Value != "" {
		t.Fatalf("refused callback session cookie = %v, want it cleared", c)
	}
	if c := cookieNamed(rec, StateCookie); c == nil || c.MaxAge >= 0 {
		t.Fatal("refused callback did not clear the state cookie")
	}
	if rig.sessions.has(testSessionID) {
		t.Fatal("the browser's earlier session survived a refused sign-in")
	}
	if n := len(rig.sessions.data); n != 0 {
		t.Fatalf("store holds %d sessions after a refused sign-in, want 0", n)
	}
	lines := signInLines(t, rig.logs)
	if len(lines) != 1 || lines[0]["decision"] != "deny" || lines[0]["subject"] != sub {
		t.Fatalf("sign-in rbac lines = %v, want one deny for %s", lines, sub)
	}
	if lines[0]["request_id"] != rec.Header().Get(RequestIDHeader) {
		t.Fatalf("rbac request_id = %v, want %q", lines[0]["request_id"], rec.Header().Get(RequestIDHeader))
	}
}

// TestUnboundUserIsRefused: a user Google vouches for but who holds no
// role binding gets a generic 403 and no session, and the session the
// browser held before is ended rather than left valid.
func TestUnboundUserIsRefused(t *testing.T) {
	t.Parallel()
	b := &bindings{bound: map[string]bool{"someone-else": true}}
	rig := newSignInRigWith(t, b)
	callback, stateCookie := rig.start(t)
	old := &http.Cookie{Name: SessionCookie, Value: testSessionID}
	rec := rig.do(http.MethodGet, callback, stateCookie, old)
	assertRefused(t, rig, rec, http.StatusForbidden, fakeSub)
	if len(b.calls) != 1 || b.calls[0] != fakeSub {
		t.Fatalf("bindings asked about %v, want [%s]", b.calls, fakeSub)
	}
	if me := rig.do(http.MethodGet, MePath, old); me.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/me with the old cookie after a refusal = %d, want 401", me.Code)
	}
}

// TestBindingLookupFailureFailsClosed: when the bindings cannot be read the
// user is refused with 503 and no session, never let in.
func TestBindingLookupFailureFailsClosed(t *testing.T) {
	t.Parallel()
	rig := newSignInRigWith(t, &bindings{bound: map[string]bool{fakeSub: true}, err: errors.New("postgres is down")})
	callback, stateCookie := rig.start(t)
	rec := rig.do(http.MethodGet, callback, stateCookie, &http.Cookie{Name: SessionCookie, Value: testSessionID})
	assertRefused(t, rig, rec, http.StatusServiceUnavailable, fakeSub)
	if strings.Contains(rec.Body.String(), "postgres") {
		t.Fatalf("refusal body leaks the error: %s", rec.Body)
	}
}

// TestNoBindingsFailsClosed: an Auth built without bindings refuses
// everyone rather than letting everyone in.
func TestNoBindingsFailsClosed(t *testing.T) {
	t.Parallel()
	rig := newSignInRigWith(t, nil)
	callback, stateCookie := rig.start(t)
	rec := rig.do(http.MethodGet, callback, stateCookie, &http.Cookie{Name: SessionCookie, Value: testSessionID})
	assertRefused(t, rig, rec, http.StatusServiceUnavailable, fakeSub)
}

// TestBoundUserIsLetIn: the gate logs an allow for a bound user, who then
// gets a session.
func TestBoundUserIsLetIn(t *testing.T) {
	t.Parallel()
	rig := newSignInRig(t)
	callback, stateCookie := rig.start(t)
	rec := rig.do(http.MethodGet, callback, stateCookie)
	if rec.Code != http.StatusFound || cookieNamed(rec, SessionCookie) == nil {
		t.Fatalf("callback = %d, want 302 with a session: %s", rec.Code, rec.Body)
	}
	lines := signInLines(t, rig.logs)
	if len(lines) != 1 || lines[0]["decision"] != "allow" || lines[0]["subject"] != fakeSub || lines[0]["domain"] != signInDomain {
		t.Fatalf("sign-in rbac lines = %v, want one allow for %s in %s", lines, fakeSub, signInDomain)
	}
}

func withSignup(mode string) func(*SignInGate) { return func(a *SignInGate) { a.WithSignup(mode) } }
func withBootstrap(c FirstAdminClaimer) func(*SignInGate) {
	return func(a *SignInGate) { a.WithBootstrap(c) }
}

// callbackAs runs the sign-in callback for fakeSub and returns the recorder.
func callbackAs(t *testing.T, rig *signInRig) *httptest.ResponseRecorder {
	t.Helper()
	callback, stateCookie := rig.start(t)
	return rig.do(http.MethodGet, callback, stateCookie, &http.Cookie{Name: SessionCookie, Value: testSessionID})
}

func assertLetIn(t *testing.T, rig *signInRig, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusFound || cookieNamed(rec, SessionCookie) == nil || cookieNamed(rec, SessionCookie).MaxAge <= 0 {
		t.Fatalf("callback = %d, want 302 with a session: %s", rec.Code, rec.Body)
	}
	lines := signInLines(t, rig.logs)
	if len(lines) != 1 || lines[0]["decision"] != "allow" {
		t.Fatalf("sign-in rbac lines = %v, want one allow", lines)
	}
}

// TestSignupModes: invite-only (the default, and anything unrecognised)
// refuses a subject with no binding; open lets it in; a bound subject gets
// in under both.
func TestSignupModes(t *testing.T) {
	t.Parallel()
	unbound := func() *bindings { return &bindings{bound: map[string]bool{"someone-else": true}} }
	for _, mode := range []string{"", settings.SignupInviteOnly, "bogus"} {
		rig := newSignInRigWith(t, unbound(), withSignup(mode))
		assertRefused(t, rig, callbackAs(t, rig), http.StatusForbidden, fakeSub)
	}
	rig := newSignInRigWith(t, unbound(), withSignup(settings.SignupOpen))
	assertLetIn(t, rig, callbackAs(t, rig))
	for _, mode := range []string{"", settings.SignupInviteOnly, settings.SignupOpen} {
		rig := newSignInRigWith(t, &bindings{bound: map[string]bool{fakeSub: true}}, withSignup(mode))
		assertLetIn(t, rig, callbackAs(t, rig))
	}
}

// TestOpenModeStillFailsClosedOnBindingsMissing: open mode does not weaken
// the nil-bindings refusal.
func TestOpenModeStillFailsClosedOnBindingsMissing(t *testing.T) {
	t.Parallel()
	rig := newSignInRigWith(t, nil, withSignup(settings.SignupOpen))
	assertRefused(t, rig, callbackAs(t, rig), http.StatusServiceUnavailable, fakeSub)
}

// TestBootstrapLetsFirstSignInIn: the unbound subject that wins the claim
// is let in whatever the mode; the next one loses the claim and is refused
// (invite-only).
func TestBootstrapLetsFirstSignInIn(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{settings.SignupInviteOnly, settings.SignupOpen} {
		b := &bindings{bound: map[string]bool{}}
		c := &firstAdmin{}
		rig := newSignInRigWith(t, b, withSignup(mode), withBootstrap(c))
		assertLetIn(t, rig, callbackAs(t, rig))
		if len(c.calls) != 1 || c.calls[0] != fakeSub {
			t.Fatalf("%s: claims %v, want one claim for %s", mode, c.calls, fakeSub)
		}
	}
	c := &firstAdmin{claimed: true}
	rig := newSignInRigWith(t, &bindings{bound: map[string]bool{}}, withBootstrap(c))
	assertRefused(t, rig, callbackAs(t, rig), http.StatusForbidden, fakeSub)
	if len(c.calls) != 1 {
		t.Fatalf("claims %v, want one", c.calls)
	}
}

// TestBootstrapLoserFallsThroughToTheMode: a claim that is not won hands
// over to the open and invite-only steps: an unbound subject is let in only
// when open.
func TestBootstrapLoserFallsThroughToTheMode(t *testing.T) {
	t.Parallel()
	rig := newSignInRigWith(t, &bindings{bound: map[string]bool{}}, withSignup(settings.SignupOpen), withBootstrap(&firstAdmin{claimed: true}))
	assertLetIn(t, rig, callbackAs(t, rig))
}

// TestBoundSubjectNeverTouchesBootstrap: a subject with a binding signs in
// under both modes without a claim, so a database failure cannot refuse it.
func TestBoundSubjectNeverTouchesBootstrap(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{settings.SignupInviteOnly, settings.SignupOpen} {
		c := &firstAdmin{err: errors.New("postgres is down")}
		rig := newSignInRigWith(t, &bindings{bound: map[string]bool{fakeSub: true}}, withSignup(mode), withBootstrap(c))
		assertLetIn(t, rig, callbackAs(t, rig))
		if len(c.calls) != 0 {
			t.Fatalf("%s: a bound subject triggered claims %v", mode, c.calls)
		}
	}
}

// TestBootstrapFailureFailsClosed: when the bootstrap state cannot be read
// or written, an unbound subject is refused with 503 in both modes and the
// body leaks nothing.
func TestBootstrapFailureFailsClosed(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{settings.SignupInviteOnly, settings.SignupOpen} {
		rig := newSignInRigWith(t, &bindings{bound: map[string]bool{}}, withSignup(mode), withBootstrap(&firstAdmin{err: errors.New("postgres is down")}))
		rec := callbackAs(t, rig)
		assertRefused(t, rig, rec, http.StatusServiceUnavailable, fakeSub)
		if strings.Contains(rec.Body.String(), "postgres") {
			t.Fatalf("refusal body leaks the error: %s", rec.Body)
		}
	}
}

// TestBootstrappedFlagStopsClaims: once a claim has been decided, later
// unbound sign-ins do not touch the table, even if it would now fail; a
// failed claim does not set the flag.
func TestBootstrappedFlagStopsClaims(t *testing.T) {
	t.Parallel()
	c := &firstAdmin{claimed: true}
	rig := newSignInRigWith(t, &bindings{bound: map[string]bool{}}, withBootstrap(c))
	assertRefused(t, rig, callbackAs(t, rig), http.StatusForbidden, fakeSub)
	c.err = errors.New("postgres is down")
	rig.logs.Reset()
	assertRefused(t, rig, callbackAs(t, rig), http.StatusForbidden, fakeSub)
	if len(c.calls) != 1 {
		t.Fatalf("claims %v, want only the first", c.calls)
	}

	// A failure leaves the flag unset, so the next sign-in asks again.
	c = &firstAdmin{err: errors.New("postgres is down")}
	rig = newSignInRigWith(t, &bindings{bound: map[string]bool{}}, withBootstrap(c))
	assertRefused(t, rig, callbackAs(t, rig), http.StatusServiceUnavailable, fakeSub)
	c.err = nil
	rig.logs.Reset()
	assertLetIn(t, rig, callbackAs(t, rig))
	if len(c.calls) != 2 {
		t.Fatalf("claims %v, want 2 (the failure did not set the flag)", c.calls)
	}
}

// TestGateOrder: the binding check precedes the claim, and open mode still
// asks for a bound subject first.
func TestGateOrder(t *testing.T) {
	t.Parallel()
	b := &bindings{bound: map[string]bool{}}
	c := &firstAdmin{claimed: true}
	rig := newSignInRigWith(t, b, withBootstrap(c))
	assertRefused(t, rig, callbackAs(t, rig), http.StatusForbidden, fakeSub)
	if len(b.calls) != 1 || len(c.calls) != 1 {
		t.Fatalf("binding checks %v, claims %v; want one of each", b.calls, c.calls)
	}
	// A binding read error is a 503 in open mode too.
	b = &bindings{err: errors.New("unreadable")}
	rig = newSignInRigWith(t, b, withSignup(settings.SignupOpen))
	assertRefused(t, rig, callbackAs(t, rig), http.StatusServiceUnavailable, fakeSub)
}

// fakeConverter is an InvitationConverter. It records each call, appends
// "invite" to order, and, when it converts (n > 0), marks the subject bound
// in b the way a real binding would.
type fakeConverter struct {
	n     int
	err   error
	b     *bindings
	order *[]string
	calls [][2]string
}

func (f *fakeConverter) ConvertInvitations(_ context.Context, sub, email string) (int, error) {
	f.calls = append(f.calls, [2]string{sub, email})
	if f.order != nil {
		*f.order = append(*f.order, "invite")
	}
	if f.err != nil {
		return 0, f.err
	}
	if f.n > 0 && f.b != nil {
		f.b.bound[sub] = true
	}
	return f.n, nil
}

func withInvitations(c InvitationConverter) func(*SignInGate) {
	return func(a *SignInGate) { a.WithInvitations(c) }
}

// TestInvitationsStepOfTheGate: a pending invitation for the verified email
// lets an unbound subject in under invite-only (which would refuse it), and
// the converter is asked with the subject and the verified email.
func TestInvitationsStepOfTheGate(t *testing.T) {
	t.Parallel()
	b := &bindings{bound: map[string]bool{}}
	c := &fakeConverter{n: 1, b: b}
	rig := newSignInRigWith(t, b, withSignup(settings.SignupInviteOnly), withInvitations(c))
	assertLetIn(t, rig, callbackAs(t, rig))
	if len(c.calls) != 1 || c.calls[0] != [2]string{fakeSub, "robin@example.com"} {
		t.Fatalf("converter calls %v, want one for %s and robin@example.com", c.calls, fakeSub)
	}
	if len(b.calls) != 2 {
		t.Fatalf("binding reads %v, want one before the conversion and one after", b.calls)
	}

	// No invitation: the converter converts nothing and invite-only refuses.
	c = &fakeConverter{}
	nb := &bindings{bound: map[string]bool{}}
	rig = newSignInRigWith(t, nb, withInvitations(c))
	assertRefused(t, rig, callbackAs(t, rig), http.StatusForbidden, fakeSub)
	if len(nb.calls) != 1 {
		t.Fatalf("binding reads %v, want one: nothing converted, so no re-read", nb.calls)
	}
	if len(c.calls) != 1 {
		t.Fatalf("converter calls %v, want one", c.calls)
	}
}

// TestInvitationsNeedAVerifiedEmail: Google says the email is unverified, so
// the identity carries none, and the converter is never asked.
func TestInvitationsNeedAVerifiedEmail(t *testing.T) {
	t.Parallel()
	b := &bindings{bound: map[string]bool{}}
	c := &fakeConverter{n: 1, b: b}
	rig := newSignInRigWith(t, b, withInvitations(c))
	rig.override("email_verified", false)
	assertRefused(t, rig, callbackAs(t, rig), http.StatusForbidden, fakeSub)
	if len(c.calls) != 0 {
		t.Fatalf("converter asked %v for an unverified email", c.calls)
	}
}

// TestInvitationsGateOrder: after bootstrap, before open and invite-only.
func TestInvitationsGateOrder(t *testing.T) {
	t.Parallel()
	// A bootstrap winner is let in before the invitations step.
	var order []string
	b := &bindings{bound: map[string]bool{}}
	c := &fakeConverter{n: 1, b: b, order: &order}
	claim := &firstAdmin{order: &order}
	rig := newSignInRigWith(t, b, withBootstrap(claim), withInvitations(c))
	assertLetIn(t, rig, callbackAs(t, rig))
	if len(order) != 1 || order[0] != "claim" {
		t.Fatalf("order %v, want only the claim: the winner skips invitations", order)
	}

	// A lost claim, then the invitations, then the mode: in open mode the
	// converter still runs although open would let the subject in anyway.
	for _, mode := range []string{settings.SignupInviteOnly, settings.SignupOpen} {
		order = nil
		b = &bindings{bound: map[string]bool{}}
		c = &fakeConverter{n: 1, b: b, order: &order}
		claim = &firstAdmin{claimed: true, order: &order}
		rig = newSignInRigWith(t, b, withSignup(mode), withBootstrap(claim), withInvitations(c))
		assertLetIn(t, rig, callbackAs(t, rig))
		if len(order) != 2 || order[0] != "claim" || order[1] != "invite" {
			t.Fatalf("%s: order %v, want claim then invite", mode, order)
		}
	}
}

// TestInvitationsForBoundAndFailing: a bound subject is converted too and a
// converter failure never refuses them; an unbound subject's failure fails
// closed (503), in both modes, because the failure may hide the binding.
func TestInvitationsForBoundAndFailing(t *testing.T) {
	t.Parallel()
	boom := errors.New("postgres is down")
	for _, mode := range []string{settings.SignupInviteOnly, settings.SignupOpen} {
		c := &fakeConverter{err: boom}
		rig := newSignInRigWith(t, &bindings{bound: map[string]bool{fakeSub: true}}, withSignup(mode), withInvitations(c))
		assertLetIn(t, rig, callbackAs(t, rig))
		if len(c.calls) != 1 {
			t.Fatalf("%s: a bound subject's converter calls = %v, want one", mode, c.calls)
		}

		c = &fakeConverter{err: boom}
		rig = newSignInRigWith(t, &bindings{bound: map[string]bool{}}, withSignup(mode), withInvitations(c))
		if mode == settings.SignupOpen {
			// Open mode admits them as if they had no invitation.
			assertLetIn(t, rig, callbackAs(t, rig))
		} else {
			assertRefused(t, rig, callbackAs(t, rig), http.StatusServiceUnavailable, fakeSub)
		}
	}
	// A binding read that fails after a conversion fails closed too.
	b := &bindings{bound: map[string]bool{}}
	c := &fakeConverter{n: 1, b: b}
	rig := newSignInRigWith(t, b, withInvitations(c))
	b.err = nil
	b.failAfter = 1
	assertRefused(t, rig, callbackAs(t, rig), http.StatusServiceUnavailable, fakeSub)
}
