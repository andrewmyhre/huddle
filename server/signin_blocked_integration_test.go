package server

import (
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/settings"
)

// A block over the real stores (IMM-2256): Postgres for the users row and the
// bindings, Redis for the sessions. Run only where both are configured.

// adminDo sends a request carrying the Admin's session.
func (rig *integrationRig) adminDo(method, target string, admin *http.Cookie) *http.Response {
	return rig.do(method, target, admin)
}

// TestIntegrationBlockEndsLiveSessionsAndRefusesSignIn: a person signs in
// and holds a session in Redis; the Admin blocks them. The session record is
// still in Redis (nothing deleted it) but every route now refuses it, a new
// sign-in is refused and creates no session, and unblocking lets them sign
// in again without their binding.
func TestIntegrationBlockEndsLiveSessionsAndRefusesSignIn(t *testing.T) {
	t.Parallel()
	rig := newIntegrationRigWith(t, integrationAdmin, settings.SignupOpen)
	const person = "100000000000000000555"
	if _, err := rig.enforcer.AddGroupingPolicy(person, "Contributor", "11111111-1111-4111-8111-111111111111"); err != nil {
		t.Fatal(err)
	}
	admin := sessionCookieOf(rig.signIn(t, integrationAdmin))
	live := sessionCookieOf(rig.signIn(t, person))
	if admin == nil || live == nil || rig.sessionKeys(t) != 2 {
		t.Fatalf("sign-ins left cookies %v %v and %d keys, want two and 2", admin, live, rig.sessionKeys(t))
	}
	if me := rig.do(http.MethodGet, MePath, live); me.StatusCode != http.StatusOK {
		t.Fatalf("GET /me before the block = %d, want 200", me.StatusCode)
	}

	path := AdminUsersPath + "/" + person + "/block"
	if res := rig.adminDo(http.MethodPost, path, live); res.StatusCode != http.StatusForbidden {
		t.Fatalf("the person blocking themselves = %d, want 403", res.StatusCode)
	}
	if res := rig.adminDo(http.MethodPost, path, admin); res.StatusCode != http.StatusOK {
		t.Fatalf("block = %d, want 200", res.StatusCode)
	}
	if n := rig.sessionKeys(t); n != 2 {
		t.Fatalf("redis holds %d session keys after the block, want 2: the block does not delete sessions", n)
	}
	if me := rig.do(http.MethodGet, MePath, live); me.StatusCode != http.StatusForbidden {
		t.Fatalf("GET /me with the blocked user's session = %d, want 403", me.StatusCode)
	}
	if ok, _ := rig.enforcer.HasGroupingPolicy(person, "Contributor", "11111111-1111-4111-8111-111111111111"); ok {
		t.Fatal("the blocked user still holds their binding")
	}

	res := rig.signIn(t, person, live)
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("sign-in of a blocked user = %d, want 403", res.StatusCode)
	}
	if c := sessionCookieOf(res); c == nil || c.MaxAge >= 0 {
		t.Fatalf("refused sign-in session cookie = %v, want it cleared", c)
	}
	if n := rig.sessionKeys(t); n != 1 {
		t.Fatalf("redis holds %d session keys after the refused sign-in, want 1: only the Admin's (the old cookie's session is ended)", n)
	}

	if res := rig.adminDo(http.MethodDelete, path, admin); res.StatusCode != http.StatusOK {
		t.Fatalf("unblock = %d, want 200", res.StatusCode)
	}
	res = rig.signIn(t, person)
	again := sessionCookieOf(res)
	if res.StatusCode != http.StatusFound || again == nil || again.MaxAge <= 0 {
		t.Fatalf("sign-in after the unblock = %d with cookie %v, want 302 and a session", res.StatusCode, again)
	}
	if me := rig.do(http.MethodGet, MePath, again); me.StatusCode != http.StatusOK {
		t.Fatalf("GET /me after the unblock = %d, want 200", me.StatusCode)
	}
	if ok, _ := rig.enforcer.HasGroupingPolicy(person, "Contributor", "11111111-1111-4111-8111-111111111111"); ok {
		t.Fatal("unblock restored the binding")
	}
}
