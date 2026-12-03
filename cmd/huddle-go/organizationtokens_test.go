package main

import (
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// TestOrganizationTokenRoutesNeedOrganizationPatch: the organization token
// management routes (IMM-2839) are registered at their paths with
// Organizations: Patch in the organization (decision 5 of IMM-2836), which
// neither token role nor any grantable custom permission holds. Their
// behaviour, the denials included, is tested in server/orgtokens_test.go
// with this same permission.
func TestOrganizationTokenRoutesNeedOrganizationPatch(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, organizationTokens: server.NewOrganizationTokenAPI(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	want := server.InOrganization(server.Permission{Resource: server.Organizations, Verb: server.Patch})
	for _, w := range []struct{ method, path, id string }{
		{http.MethodGet, server.OrganizationTokensPath, "list-organization-tokens"},
		{http.MethodPost, server.OrganizationTokensPath, "create-organization-token"},
		{http.MethodDelete, server.OrganizationTokenPath, "revoke-organization-token"},
		{http.MethodPost, server.OrganizationTokenRotatePath, "rotate-organization-token"},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		if r.Method != w.method || r.Path != w.path || r.Permission != want {
			t.Errorf("route %s = %+v, want %s %s Organizations: Patch in the organization", w.id, r, w.method, w.path)
		}
	}
}
