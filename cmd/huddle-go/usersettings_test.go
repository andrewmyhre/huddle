package main

import (
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// TestUserSettingsRoutesAreAuthenticated: the user settings routes
// (IMM-2014) are registered at /api/v1/me/settings as Authenticated, which
// the guard refuses to every project token. Their behaviour, the token
// refusal included, is tested in server/usersettings_test.go with this same
// permission.
func TestUserSettingsRoutesAreAuthenticated(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, userSettings: server.NewUserSettingsAPI(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	for _, w := range []struct{ method, id string }{
		{http.MethodGet, "get-my-settings"},
		{http.MethodPatch, "patch-my-settings"},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		if r.Method != w.method || r.Path != "/api/v1/me/settings" || r.Permission != server.Authenticated {
			t.Errorf("route %s = %+v, want %s /api/v1/me/settings Authenticated", w.id, r, w.method)
		}
	}
}
