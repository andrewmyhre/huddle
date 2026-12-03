package server

import (
	"fmt"

	"context"
	"errors"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"net/http"
	"testing"
	"time"
)

// The login routes over the real subscription registry (IMM-2956 with
// IMM-2961): ClaudeSubscriptionLogins on a real Postgres, a fake harness. Runs
// only where HUDDLE_TEST_DATABASE_URL is set.

// registryLoginRig is a login relay whose store is the registry.
func registryLoginRig(t *testing.T) (*subscriptionRig, *loginRig) {
	t.Helper()
	srig := newSubscriptionRig(t)
	lrig := &loginRig{
		t:        t,
		launcher: &fakeLoginLauncher{url: clURL, logoutOK: true},
		logs:     &lockedLog{},
		users:    []string{subUserA, subUserB, subOrgOwner, subAdmin},
	}
	log := bufferLogger(lrig.logs)
	lrig.api = NewClaudeLoginAPI(ClaudeSubscriptionLogins{A: srig.api}, "img", log)
	lrig.api.urlWait, lrig.api.resultWait = 2*time.Second, 2*time.Second
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); lrig.api.Wait() })
	lrig.api.Start(ctx, lrig.launcher)
	lrig.h = lrig.router(lrig.api, log)
	return srig, lrig
}

// A first sign-in runs through to MarkActive: pending_login while it runs,
// then active with the account the CLI reported and the attempt cleared. The
// harness is launched on the subscription's own volume.
func TestClaudeLoginRegistrySignIn(t *testing.T) {
	srig, lrig := registryLoginRig(t)
	s := srig.mustCreate(subUserA, "")
	wantStatus(t, lrig.start(subUserA, s.ID), http.StatusOK)
	if st, _, _, _, _ := srig.status(s.ID); st != SubscriptionPendingLogin {
		t.Fatalf("status while signing in = %s, want pending_login", st)
	}
	if started, _ := srig.attempt(s.ID); !started.Valid {
		t.Error("MarkLoginStarted recorded no attempt")
	}
	if got := lrig.launcher.last().spec.Login.AuthClaim; got != "claude-auth-"+s.ID {
		t.Errorf("launched on claim %q", got)
	}
	wantStatus(t, lrig.code(subUserA, s.ID, clGood), http.StatusOK)
	lrig.waitIdle(s.ID)
	st, email, org, login, _ := srig.status(s.ID)
	if st != SubscriptionActive || email.String != "owner@example.com" || org.String != "Owner Org" || !login.Valid {
		t.Fatalf("after the sign-in: %s %v %v %v", st, email, org, login)
	}
	if started, failed := srig.attempt(s.ID); started.Valid || failed.Valid {
		t.Errorf("the attempt columns were not cleared: %v %v", started, failed)
	}
}

// Another user's subscription is 404 on every route, for an Organization
// Owner and the Admin too, and nothing is launched or written.
func TestClaudeLoginRegistryIsOwnerKeyed(t *testing.T) {
	srig, lrig := registryLoginRig(t)
	s := srig.mustCreate(subUserA, "")
	for _, who := range []string{subUserB, subOrgOwner, subAdmin} {
		wantStatus(t, lrig.start(who, s.ID), http.StatusNotFound)
		wantStatus(t, lrig.code(who, s.ID, clGood), http.StatusNotFound)
		wantStatus(t, lrig.do(who, http.MethodDelete, clPath(MeSubscriptionLoginPath, s.ID), ""), http.StatusNotFound)
		wantStatus(t, lrig.do(who, http.MethodPost, clPath(MeSubscriptionLogoutPath, s.ID), ""), http.StatusNotFound)
	}
	wantStatus(t, lrig.start(subUserA, "00000000-0000-4000-8000-000000000000"), http.StatusNotFound)
	lrig.launcher.mu.Lock()
	n := len(lrig.launcher.launched)
	lrig.launcher.mu.Unlock()
	if n != 0 {
		t.Errorf("%d harnesses were launched for another user's subscription", n)
	}
	if st, _, _, _, _ := srig.status(s.ID); st != SubscriptionPendingLogin {
		t.Errorf("status = %s, want it untouched", st)
	}
	if started, failed := srig.attempt(s.ID); started.Valid || failed.Valid {
		t.Errorf("another user's call recorded an attempt: %v %v", started, failed)
	}
}

// A failed first sign-in is error (MarkError, no reason stored; the reason is
// only in the 422). A failed or cancelled re-login of an active subscription
// leaves it active with its account, and records the failure beside it.
func TestClaudeLoginRegistryFailures(t *testing.T) {
	srig, lrig := registryLoginRig(t)
	bad := "WRONGc0de-abcdefgh#WRONGstate-12345678"

	first := srig.mustCreate(subUserA, "first")
	wantStatus(t, lrig.start(subUserA, first.ID), http.StatusOK)
	rec := lrig.code(subUserA, first.ID, bad)
	wantStatus(t, rec, http.StatusUnprocessableEntity)
	lrig.waitIdle(first.ID)
	if st, _, _, _, _ := srig.status(first.ID); st != SubscriptionError {
		t.Errorf("a failed first sign-in is %s, want error", st)
	}
	if started, failed := srig.attempt(first.ID); started.Valid || !failed.Valid {
		t.Errorf("attempt after a failure: started %v failed %v", started, failed)
	}

	// An active subscription: sign in, then fail a re-login, then cancel one.
	act := srig.mustCreate(subUserA, "active")
	wantStatus(t, lrig.start(subUserA, act.ID), http.StatusOK)
	wantStatus(t, lrig.code(subUserA, act.ID, clGood), http.StatusOK)
	lrig.waitIdle(act.ID)
	wantStatus(t, lrig.start(subUserA, act.ID), http.StatusOK)
	if st, _, _, _, _ := srig.status(act.ID); st != SubscriptionActive {
		t.Fatalf("a re-login in progress took the subscription out of service: %s", st)
	}
	wantStatus(t, lrig.code(subUserA, act.ID, bad), http.StatusUnprocessableEntity)
	lrig.waitIdle(act.ID)
	st, email, _, _, _ := srig.status(act.ID)
	if st != SubscriptionActive || email.String != "owner@example.com" {
		t.Fatalf("after a failed re-login: %s %v, want active with its account", st, email)
	}
	if _, failed := srig.attempt(act.ID); !failed.Valid {
		t.Error("the failed re-login was not recorded")
	}
	if _, err := srig.api.OpenSubscription(context.Background(), subUserA, act.ID); err != nil {
		t.Errorf("OpenSubscription after a failed re-login: %v", err)
	}
	wantStatus(t, lrig.start(subUserA, act.ID), http.StatusOK)
	wantStatus(t, lrig.do(subUserA, http.MethodDelete, clPath(MeSubscriptionLoginPath, act.ID), ""), http.StatusNoContent)
	lrig.waitIdle(act.ID)
	if st, _, _, _, _ := srig.status(act.ID); st != SubscriptionActive {
		t.Errorf("a cancelled re-login left %s, want active", st)
	}
}

// Sign-out runs through MarkSignedOut: signed_out, the account forgotten.
func TestClaudeLoginRegistrySignOut(t *testing.T) {
	srig, lrig := registryLoginRig(t)
	s := srig.mustCreate(subUserA, "")
	wantStatus(t, lrig.start(subUserA, s.ID), http.StatusOK)
	wantStatus(t, lrig.code(subUserA, s.ID, clGood), http.StatusOK)
	lrig.waitIdle(s.ID)
	wantStatus(t, lrig.do(subUserA, http.MethodPost, clPath(MeSubscriptionLogoutPath, s.ID), ""), http.StatusOK)
	lrig.waitIdle(s.ID)
	st, email, org, _, _ := srig.status(s.ID)
	if st != SubscriptionSignedOut || email.Valid || org.Valid {
		t.Fatalf("after sign-out: %s %v %v", st, email, org)
	}
}

// The adapter itself: CheckOwner is owner-keyed in any status, and every
// registry miss is the relay's not-found.
func TestClaudeSubscriptionLoginsAdapter(t *testing.T) {
	srig := newSubscriptionRig(t)
	l := ClaudeSubscriptionLogins{A: srig.api}
	ctx := context.Background()
	s := srig.mustCreate(subUserA, "")
	if err := l.CheckOwner(ctx, subUserA, s.ID); err != nil {
		t.Fatalf("CheckOwner of the owner's own: %v", err)
	}
	for _, id := range []string{s.ID, "junk", "00000000-0000-4000-8000-000000000000"} {
		if err := l.CheckOwner(ctx, subUserB, id); !errors.Is(err, ErrSubscriptionNotFound) {
			t.Errorf("CheckOwner(%q) as another user = %v, want ErrSubscriptionNotFound", id, err)
		}
	}
	for name, call := range map[string]func() error{
		"MarkLoginStarted": func() error { return l.MarkLoginStarted(ctx, subUserB, s.ID) },
		"MarkActive":       func() error { return l.MarkActive(ctx, subUserB, s.ID, "", "") },
		"MarkSignedOut":    func() error { return l.MarkSignedOut(ctx, subUserB, s.ID) },
		"MarkError":        func() error { return l.MarkError(ctx, subUserB, s.ID, "why") },
	} {
		if err := call(); !errors.Is(err, ErrSubscriptionNotFound) || errors.Is(err, ErrNoSubscription) {
			t.Errorf("%s as another user = %v, want exactly ErrSubscriptionNotFound", name, err)
		}
	}
	// A failure is recorded without its reason: no column could hold it.
	if err := l.MarkError(ctx, subUserA, s.ID, "the reason"); err != nil {
		t.Fatal(err)
	}
	if st, _, _, _, _ := srig.status(s.ID); st != SubscriptionError {
		t.Errorf("MarkError left %s", st)
	}
}

// IMM-2960: a launch that reports busy with no login running (a pod still
// terminating) must leave the row exactly as it was, including a previous
// error. Real SQL, so status, both timestamps and the error are compared.
func TestClaudeLoginRegistryBusyLaunchRestoresRow(t *testing.T) {
	srig, lrig := registryLoginRig(t)
	s := srig.mustCreate(subUserA, "")
	l := ClaudeSubscriptionLogins{A: srig.api}
	if err := l.MarkError(context.Background(), subUserA, s.ID, "x"); err != nil {
		t.Fatal(err)
	}
	st0, _, _, _, _ := srig.status(s.ID)
	started0, failed0 := srig.attempt(s.ID)
	if st0 != SubscriptionError || started0.Valid || !failed0.Valid {
		t.Fatalf("setup: %s %v %v", st0, started0, failed0)
	}
	lrig.launcher.err = fmt.Errorf("kube: create pod: %w", runtime.ErrLoginBusy)
	wantStatus(t, lrig.start(subUserA, s.ID), http.StatusConflict)
	st, _, _, _, _ := srig.status(s.ID)
	started, failed := srig.attempt(s.ID)
	if st != st0 || started != started0 || failed != failed0 {
		t.Errorf("row after a busy launch: %s %v %v, want %s %v %v", st, started, failed, st0, started0, failed0)
	}
}

// The restore is conditional: a row whose marker is no longer the one this
// start wrote (a login really started meanwhile) is left alone.
func TestClaudeLoginRegistryRestoreIsConditional(t *testing.T) {
	srig := newSubscriptionRig(t)
	l := ClaudeSubscriptionLogins{A: srig.api}
	ctx := context.Background()
	s := srig.mustCreate(subUserA, "")
	prior, _ := l.LoginMarker(ctx, subUserA, s.ID)
	if err := l.MarkLoginStarted(ctx, subUserA, s.ID); err != nil {
		t.Fatal(err)
	}
	written, _ := l.LoginMarker(ctx, subUserA, s.ID)
	time.Sleep(5 * time.Millisecond)
	if err := l.MarkLoginStarted(ctx, subUserA, s.ID); err != nil { // a later, real start
		t.Fatal(err)
	}
	if err := l.RestoreLoginMarker(ctx, subUserA, s.ID, prior, written); err != nil {
		t.Fatal(err)
	}
	if started, _ := srig.attempt(s.ID); !started.Valid {
		t.Error("the restore clobbered a newer login marker")
	}
}
