package server

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/settings"
)

// Step 1 of the sign-in gate (IMM-2256): a blocked subject is refused, 403,
// before anything else, in both modes.

type fakeBlocklist struct {
	blocked map[string]bool
	err     error
	calls   []string
}

func (f *fakeBlocklist) IsSubjectBlocked(_ context.Context, sub string) (bool, error) {
	f.calls = append(f.calls, sub)
	if f.err != nil {
		return false, f.err
	}
	return f.blocked[sub], nil
}

func withBlocklist(b SignInBlocklist) func(*SignInGate) {
	return func(a *SignInGate) { a.WithBlocked(b) }
}

// TestBlockedUserIsRefusedAtSignIn: refused in both modes, whether or not
// they still hold a binding, and before the bindings, the bootstrap and the
// invitations are even asked.
func TestBlockedUserIsRefusedAtSignIn(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{settings.SignupInviteOnly, settings.SignupOpen} {
		for _, bound := range []bool{true, false} {
			b := &bindings{bound: map[string]bool{fakeSub: bound}}
			claim := &firstAdmin{}
			conv := &fakeConverter{n: 1, b: b}
			bl := &fakeBlocklist{blocked: map[string]bool{fakeSub: true}}
			rig := newSignInRigWith(t, b, withSignup(mode), withBootstrap(claim), withInvitations(conv), withBlocklist(bl))
			assertRefused(t, rig, callbackAs(t, rig), http.StatusForbidden, fakeSub)
			if len(bl.calls) != 1 || bl.calls[0] != fakeSub {
				t.Errorf("%s bound=%v: blocklist asked %v, want [%s]", mode, bound, bl.calls, fakeSub)
			}
			if len(b.calls) != 0 || len(claim.calls) != 0 || len(conv.calls) != 0 {
				t.Errorf("%s bound=%v: a blocked subject reached the bindings %v, the bootstrap %v or the invitations %v",
					mode, bound, b.calls, claim.calls, conv.calls)
			}
			if n := rig.users.upserts; n != 0 {
				t.Errorf("%s bound=%v: a refused sign-in was recorded %d times", mode, bound, n)
			}
		}
	}
}

// TestBlockedFirstAdminCandidateIsRefused: on a never-bootstrapped instance a
// blocked subject does not become the Admin.
func TestBlockedFirstAdminCandidateIsRefused(t *testing.T) {
	t.Parallel()
	b := &bindings{bound: map[string]bool{}}
	claim := &firstAdmin{}
	rig := newSignInRigWith(t, b, withBootstrap(claim), withBlocklist(&fakeBlocklist{blocked: map[string]bool{fakeSub: true}}))
	assertRefused(t, rig, callbackAs(t, rig), http.StatusForbidden, fakeSub)
	if claim.claimed {
		t.Fatal("a blocked subject claimed the first Admin")
	}
}

// TestBlockedReadFailureFailsClosed: when the block cannot be read the user
// is refused with 503, not let in, and nothing else is asked.
func TestBlockedReadFailureFailsClosed(t *testing.T) {
	t.Parallel()
	b := &bindings{bound: map[string]bool{fakeSub: true}}
	bl := &fakeBlocklist{err: errors.New("postgres is down")}
	rig := newSignInRigWith(t, b, withBlocklist(bl))
	assertRefused(t, rig, callbackAs(t, rig), http.StatusServiceUnavailable, fakeSub)
	if len(b.calls) != 0 {
		t.Fatalf("bindings read %v after the block read failed", b.calls)
	}
}

// TestUnblockedUserSignsIn: a subject who is not blocked, or no longer is,
// passes step 1 and is decided by the later steps.
func TestUnblockedUserSignsIn(t *testing.T) {
	t.Parallel()
	bl := &fakeBlocklist{blocked: map[string]bool{"someone-else": true}}
	rig := newSignInRigWith(t, &bindings{bound: map[string]bool{fakeSub: true}}, withBlocklist(bl))
	assertLetIn(t, rig, callbackAs(t, rig))

	bl = &fakeBlocklist{blocked: map[string]bool{fakeSub: true}}
	rig = newSignInRigWith(t, &bindings{bound: map[string]bool{fakeSub: true}}, withBlocklist(bl))
	assertRefused(t, rig, callbackAs(t, rig), http.StatusForbidden, fakeSub)
	bl.blocked[fakeSub] = false // unblocked
	rig = newSignInRigWith(t, &bindings{bound: map[string]bool{fakeSub: true}}, withBlocklist(bl))
	assertLetIn(t, rig, callbackAs(t, rig))
}
