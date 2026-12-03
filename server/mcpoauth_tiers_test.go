package server

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
)

// The organization and install tiers' sign-in routes (IMM-2742) over the
// project rig's fake authorization server: the same flow, another realm.

var (
	orgMCPRead    = Permission{Resource: OrganizationMCPServers, Verb: Read}
	orgMCPCreate  = Permission{Resource: OrganizationMCPServers, Verb: Create}
	orgMCPPatch   = Permission{Resource: OrganizationMCPServers, Verb: Patch}
	orgMCPDelete  = Permission{Resource: OrganizationMCPServers, Verb: Delete}
	instMCPRead   = Permission{Resource: InstallMCPServers, Verb: Read}
	instMCPCreate = Permission{Resource: InstallMCPServers, Verb: Create}
	instMCPPatch  = Permission{Resource: InstallMCPServers, Verb: Patch}
	instMCPDelete = Permission{Resource: InstallMCPServers, Verb: Delete}
)

// scopedGrant is the key domainGrants.scoped reads for a permission in an
// organization ("" for the global domain).
func scopedGrant(org string, perms ...Permission) map[string]bool {
	out := map[string]bool{}
	for _, p := range perms {
		out["|"+org+"|"+string(p.Resource)+"|"+string(p.Verb)] = true
	}
	return out
}

// newTierOAuthRig is the OAuth rig with its one server moved to tier, and the
// caller allowed Patch and Delete there and nowhere else.
func newTierOAuthRig(t *testing.T, tier string) *oauthRig {
	t.Helper()
	r := newOAuthRig(t, "oauth")
	r.tier = tier
	r.db.memMCPStore.mu.Lock()
	row := &r.db.memMCPStore.rows[0]
	row.ProjectID = pgtype.UUID{}
	if tier == MCPTierOrganization {
		row.OrganizationID = r.org
	}
	r.db.memMCPStore.mu.Unlock()
	r.grantTier()
	return r
}

func (r *oauthRig) grantTier() {
	switch r.tier {
	case MCPTierOrganization:
		r.authz.setScoped(scopedGrant(db.OrganizationDomain(r.org), orgMCPPatch, orgMCPDelete))
	case MCPTierInstall:
		r.authz.setScoped(scopedGrant("", instMCPPatch, instMCPDelete))
	}
}

func TestMCPTierSignInEndToEnd(t *testing.T) {
	for _, tc := range []struct{ tier, path string }{{MCPTierOrganization, "/orgs/"}, {MCPTierInstall, "/admin"}} {
		t.Run(tc.tier, func(t *testing.T) {
			r := newTierOAuthRig(t, tc.tier)
			loc := r.signIn(`{}`)
			q := loc.Query()
			wantPath := "/admin"
			if tc.tier == MCPTierOrganization {
				wantPath = "/orgs/" + uuidString(r.org)
			}
			if loc.Path != wantPath || q.Get("tab") != "mcp" || q.Get("mcp_server") != "fake" || q.Get("mcp_result") != "connected" || q.Get("edit") != "" {
				t.Fatalf("redirect %s", loc)
			}
			if !r.connected() {
				t.Fatal("the server is not connected")
			}
			// Disconnect and set a client work through the same realm.
			if rec := r.do(http.MethodPost, r.path(ProjectMCPServerDisconnectPath), "", testSessionID); rec.Code != 200 {
				t.Fatalf("disconnect %d %s", rec.Code, rec.Body)
			}
			if r.connected() {
				t.Fatal("still connected after disconnect")
			}
			if rec := r.do(http.MethodPatch, r.path(ProjectMCPServerOAuthClientPath), `{"client_id":"abc"}`, testSessionID); rec.Code != 200 {
				t.Fatalf("set client %d %s", rec.Code, rec.Body)
			}
		})
	}
}

// A server is reached only through its own realm's routes.
func TestMCPTierSignInIsTiedToItsRealm(t *testing.T) {
	r := newTierOAuthRig(t, MCPTierOrganization)
	other, _ := newUUID()
	for name, path := range map[string]string{
		"another organization": "/api/v1/orgs/" + uuidString(other) + "/mcp-servers/" + uuidString(r.srv) + "/connect",
		"the install tier":     "/api/v1/admin/mcp-servers/" + uuidString(r.srv) + "/connect",
		"the project tier":     "/api/v1/projects/" + r.proj + "/mcp-servers/" + uuidString(r.srv) + "/connect",
	} {
		r.authz.setScoped(scopedGrant(db.OrganizationDomain(other), orgMCPPatch))
		r.authz.set(grantsIn(r.proj, mcpPatch))
		if rec := r.do(http.MethodPost, path, `{}`, testSessionID); rec.Code != http.StatusNotFound && rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s, want 404 or 403", name, rec.Code, rec.Body)
		}
	}
	// With every grant in place, other realms still do not find it: 404.
	r.authz.setScoped(map[string]bool{
		"|" + db.OrganizationDomain(other) + "|OrganizationMCPServers|Patch": true,
		"||InstallMCPServers|Patch":          true,
		r.proj + "||ProjectMCPServers|Patch": true,
	})
	for name, path := range map[string]string{
		"another organization": "/api/v1/orgs/" + uuidString(other) + "/mcp-servers/" + uuidString(r.srv) + "/connect",
		"the install tier":     "/api/v1/admin/mcp-servers/" + uuidString(r.srv) + "/connect",
		"the project tier":     "/api/v1/projects/" + r.proj + "/mcp-servers/" + uuidString(r.srv) + "/connect",
	} {
		if rec := r.do(http.MethodPost, path, `{}`, testSessionID); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s, want 404", name, rec.Code, rec.Body)
		}
	}
}

// The permission is checked again when the sign-in finishes, in the realm.
func TestMCPTierCallbackRechecksThePermission(t *testing.T) {
	for _, tier := range []string{MCPTierOrganization, MCPTierInstall} {
		t.Run(tier, func(t *testing.T) {
			r := newTierOAuthRig(t, tier)
			cb := r.browse(r.authorizeURL(`{}`))
			r.authz.setScoped(map[string]bool{}) // the role was lost meanwhile
			loc := r.callback(cb, testSessionID)
			if loc.Query().Get("mcp_result") != "error" || loc.Query().Get("mcp_error") != mcpReasonDenied {
				t.Fatalf("redirect %s", loc)
			}
			if r.connected() {
				t.Fatal("connected without the permission")
			}
			// A project permission does not stand in for the tier's.
			r2 := newTierOAuthRig(t, tier)
			cb = r2.browse(r2.authorizeURL(`{}`))
			r2.authz.setScoped(scopedGrant(db.OrganizationDomain(r2.org), Permission{Resource: ProjectMCPServers, Verb: Patch}))
			if loc := r2.callback(cb, testSessionID); loc.Query().Get("mcp_error") != mcpReasonDenied {
				t.Fatalf("redirect %s", loc)
			}
		})
	}
}

// The install organization is no organization: its id never gets a sign-in.
func TestMCPTierRefusesTheInstallOrganizationID(t *testing.T) {
	r := newTierOAuthRig(t, MCPTierInstall)
	if _, err := orgRealmOf(db.InstallOrganizationID); err == nil {
		t.Fatal("orgRealmOf accepted the install organization")
	}
	r.org, _ = parseUUID(db.InstallOrganizationID)
	r.api.authz = allowAll{} // even a grant of everything finds no such organization
	if r.api.mayPatch(t.Context(), testSub, organizationMCPRealm(r.org)) {
		t.Fatal("mayPatch allowed the install organization")
	}
}

// The personal realm is its owner's by subject (IMM-2746): a grant of
// everything does not let another user, or nobody, finish a personal sign-in.
func TestMCPPersonalRealmIsTheOwnersOnly(t *testing.T) {
	r := newTierOAuthRig(t, MCPTierInstall)
	r.api.authz = allowAll{}
	ctx := t.Context()
	if !r.api.mayPatch(ctx, testSub, personalMCPRealm(testSub)) {
		t.Error("the owner may not finish their own sign-in")
	}
	if r.api.mayPatch(ctx, "someone-else", personalMCPRealm(testSub)) {
		t.Error("mayPatch let another user finish the owner's sign-in")
	}
	if r.api.mayPatch(ctx, "", personalMCPRealm("")) {
		t.Error("mayPatch let nobody finish a personal sign-in")
	}
}

func TestMCPTierLoopbackCompletes(t *testing.T) {
	r := newTierOAuthRig(t, MCPTierOrganization)
	r.setCallback(MCPCallbackLoopback)
	rec := r.complete(r.pasted(), testSessionID)
	if rec.Code != http.StatusOK || !r.connected() {
		t.Fatalf("complete = %d: %s", rec.Code, rec.Body)
	}
	// A pasted address of a sign-in started in another realm is expired.
	p := newLoopbackRig(t)
	pasted := p.pasted()
	r2 := newTierOAuthRig(t, MCPTierOrganization)
	r2.setCallback(MCPCallbackLoopback)
	// Same state store contents are not shared, so move the record across.
	for id, d := range p.states.data {
		if d["kind"] == mcpOAuthKind {
			r2.states.data[id] = d
		}
	}
	if rec := r2.complete(pasted, testSessionID); rec.Code != http.StatusGone {
		t.Fatalf("a project's sign-in completed in an organization: %d %s", rec.Code, rec.Body)
	}
}

func TestMCPRealmState(t *testing.T) {
	org, _ := newUUID()
	proj, _ := newUUID()
	for _, r := range []mcpRealm{projectMCPRealm(proj), organizationMCPRealm(org), installMCPRealm()} {
		got, ok := mcpRealmOfState(r.state())
		if !ok || got != r || !r.inState(r.state()) {
			t.Errorf("%s round trip: %v %v", r.tier, got, ok)
		}
	}
	// A record with no tier is a project's; a bad one parses to nothing.
	if got, ok := mcpRealmOfState(map[string]string{"project": uuidString(proj)}); !ok || got != projectMCPRealm(proj) {
		t.Errorf("legacy record: %v %v", got, ok)
	}
	for _, bad := range []map[string]string{{"tier": "organization"}, {"tier": "personal"}, {"project": "x"}} {
		if _, ok := mcpRealmOfState(bad); ok {
			t.Errorf("%v parsed", bad)
		}
	}
	org2, _ := newUUID()
	proj2, _ := newUUID()
	if organizationMCPRealm(org).inState(organizationMCPRealm(org2).state()) || projectMCPRealm(proj).inState(projectMCPRealm(proj2).state()) {
		t.Error("a realm accepted another's record of the same tier")
	}
	if projectMCPRealm(proj).inState(organizationMCPRealm(org).state()) || installMCPRealm().inState(projectMCPRealm(proj).state()) {
		t.Error("a realm accepted another's record")
	}
	if u, _ := url.Parse(installMCPRealm().settingsURL("x", "connected", "")); u.Path != "/admin" {
		t.Errorf("install settings url %s", u)
	}
}

// TestPersonalSettingsURLIsTheAccountPage (IMM-2750): a personal sign-in ends
// on /account, the page that shows the outcome, with the name and the fixed
// reason as query values and nothing else.
func TestPersonalSettingsURLIsTheAccountPage(t *testing.T) {
	t.Parallel()
	u, err := url.Parse(personalMCPRealm("u-1").settingsURL("my_wiki", "error", mcpReasonDenied))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Path != "/account" || q.Get("mcp_result") != "error" || q.Get("mcp_server") != "my_wiki" || q.Get("mcp_error") != "denied" || len(q) != 3 {
		t.Errorf("personal settings url = %s", u)
	}
	if got := personalSettingsURL("", "connected", ""); got != "/account?mcp_result=connected" {
		t.Errorf("no name, no reason = %s", got)
	}
}
