package main

import (
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// Every Claude subscription route is Authenticated and nothing more (IMM-2956):
// the handlers key by the caller's own subject, so a permission here would be
// both wrong (no role holds it for a user's own subscriptions) and an opening
// for a role to reach another user's.
func TestSubscriptionRoutesNeedOnlyASignIn(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{},
		subscriptions: server.NewClaudeSubscriptionAPI(nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range router.Routes() {
		if !strings.HasPrefix(r.Path, "/api/v1/me/subscriptions") {
			continue
		}
		n++
		if r.Permission != server.Authenticated {
			t.Errorf("%s %s needs %v, want Authenticated", r.Method, r.Path, r.Permission)
		}
	}
	if n != 4 {
		t.Errorf("%d subscription routes, want 4", n)
	}
}
