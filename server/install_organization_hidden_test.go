package server

import (
	"context"
	"go.uber.org/zap"
	"net/http"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

const hiddenInstallSlug = "install-hidden"

// installRig is the project rig with the reserved install organization row
// inserted (plan item 1b will do this at the first install provider), next to
// the ordinary organization "visible".
func installRig(t *testing.T) *projectRig {
	t.Helper()
	rig := newProjectRig(t)
	if _, err := rig.pool.Exec(context.Background(),
		`INSERT INTO organizations (id, slug, name, created_by, is_install) VALUES ($1, $2, 'Install', 'system', true)`,
		db.InstallOrganizationID, hiddenInstallSlug); err != nil {
		t.Fatal(err)
	}
	rig.createOrg(t, "visible")
	return rig
}

// TestInstallOrganizationHiddenFromRoutes (IMM-2726): the install row is in
// no organization route's reach. The Admin, who may read every organization,
// still gets 404 for a read by id and by slug and a refusal for every write, finds it in neither
// the organization list nor the Admin's counts, and cannot put a project,
// binding or invitation in it.
func TestInstallOrganizationHiddenFromRoutes(t *testing.T) {
	t.Parallel()
	rig := installRig(t)

	for _, ref := range []string{db.InstallOrganizationID, hiddenInstallSlug} {
		for _, c := range []struct{ method, path, body string }{
			{http.MethodGet, OrganizationsPath + "/" + ref, ""},
			{http.MethodPatch, OrganizationsPath + "/" + ref, `{"name":"X"}`},
			{http.MethodDelete, OrganizationsPath + "/" + ref, ""},
			{http.MethodGet, OrganizationsPath + "/" + ref + "/bindings", ""},
			{http.MethodPost, OrganizationsPath + "/" + ref + "/bindings", `{"subject":"` + subReaderA + `","role":"` + db.OrganizationManagerRole + `"}`},
			{http.MethodGet, OrganizationsPath + "/" + ref + "/invitations", ""},
			{http.MethodPost, OrganizationsPath + "/" + ref + "/projects", `{"slug":"p","name":"P"}`},
		} {
			rec := rig.do(t, subAdmin, c.method, c.path, c.body)
			// Reads are 404 (no such organization). A write names no
			// organization the guard can resolve, so it is judged in the
			// global domain, where the Admin holds no organization verb: 403.
			// Either way it must not succeed.
			if rec.Code != http.StatusNotFound && rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusForbidden {
				t.Errorf("%s %s = %d %s, want 404, 422 or 403", c.method, c.path, rec.Code, rec.Body)
			}
			if c.method == http.MethodGet && rec.Code != http.StatusNotFound {
				t.Errorf("%s %s = %d %s, want 404", c.method, c.path, rec.Code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "Install") {
				t.Errorf("%s %s leaked the install row: %s", c.method, c.path, rec.Body)
			}
		}
	}

	rec := rig.do(t, subAdmin, http.MethodGet, OrganizationsPath, "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), hiddenInstallSlug) || strings.Contains(rec.Body.String(), db.InstallOrganizationID) || !strings.Contains(rec.Body.String(), `"visible"`) {
		t.Errorf("GET /orgs = %d %s; want the ordinary organization and not the install row", rec.Code, rec.Body)
	}
	rec = rig.do(t, subAdmin, http.MethodGet, AdminOrganizationsPath, "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), hiddenInstallSlug) || strings.Contains(rec.Body.String(), db.InstallOrganizationID) || !strings.Contains(rec.Body.String(), `"visible"`) {
		t.Errorf("GET admin organizations = %d %s; want the ordinary organization and not the install row", rec.Code, rec.Body)
	}

	// The install row is still there: nothing above touched it.
	got, err := sqlc.New(rig.pool).GetInstallOrganizationInternal(context.Background())
	if err != nil || got.Name != "Install" {
		t.Errorf("install row after the refused calls = %+v, %v", got, err)
	}
}

// TestInstallOrganizationNotCountedByMe: GET /me's multiple_organizations
// counts what ListOrganizations returns, so an install row beside a single
// ordinary organization must not make the UI put the organization in paths.
func TestInstallOrganizationNotCountedByMe(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t) // the default organization is seeded by the rig's migrations
	if _, err := rig.pool.Exec(context.Background(),
		`INSERT INTO organizations (id, slug, name, created_by, is_install) VALUES ($1, $2, 'Install', 'system', true)`,
		db.InstallOrganizationID, hiddenInstallSlug); err != nil {
		t.Fatal(err)
	}
	all, err := sqlc.New(rig.pool).ListOrganizations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	me, err := NewMe(nil, sqlc.New(rig.pool), nil)(noteRequestSession(context.Background(), &Session{UserID: subAdmin}), &struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if want := len(all) > 1; me.Body.MultipleOrganizations != want {
		t.Errorf("multiple_organizations = %v with %d visible organizations", me.Body.MultipleOrganizations, len(all))
	}
}

type orgRouteIn struct {
	OrgID string `path:"orgID"`
}
type orgRouteProviderIn struct {
	OrgID      string `path:"orgID"`
	ProviderID string `path:"providerID"`
}
type orgRouteServerIn struct {
	OrgID    string `path:"orgID"`
	ServerID string `path:"serverID"`
}
type orgRouteTokenIn struct {
	OrgID   string `path:"orgID"`
	TokenID string `path:"tokenID"`
}
type orgRouteSkillIn struct {
	OrgID   string `path:"orgID"`
	SkillID string `path:"skillID"`
}
type orgRouteInvitationIn struct {
	OrgID        string `path:"orgID"`
	InvitationID string `path:"invitationID"`
}

// installGuardedRoutes is every route with {orgID} in its path
// (cmd/huddle-go's TestOrganizationRoutesAreTheInstallGuardedSet pins that
// this list equals the registry, so a new organization route fails there
// until it is added here).
var installGuardedRoutes = []string{
	"DELETE /api/v1/orgs/{orgID}",
	"DELETE /api/v1/orgs/{orgID}/bindings",
	"DELETE /api/v1/orgs/{orgID}/integrations/{kind}",
	"DELETE /api/v1/orgs/{orgID}/invitations/{invitationID}",
	"DELETE /api/v1/orgs/{orgID}/mcp-servers/{serverID}",
	"DELETE /api/v1/orgs/{orgID}/profiles/{profileID}",
	"DELETE /api/v1/orgs/{orgID}/providers/{providerID}",
	"DELETE /api/v1/orgs/{orgID}/skills/{skillID}",
	"DELETE /api/v1/orgs/{orgID}/tokens/{tokenID}",
	"DELETE /api/v1/orgs/{orgID}/workflows/{workflowID}",
	"DELETE /api/v1/orgs/{orgID}/workflows/{workflowID}/links/{linkID}",
	"DELETE /api/v1/orgs/{orgID}/workflows/{workflowID}/steps/{stepID}",
	"GET /api/v1/orgs/{orgID}",
	"GET /api/v1/orgs/{orgID}/bindings",
	"GET /api/v1/orgs/{orgID}/email",
	"GET /api/v1/orgs/{orgID}/instructions",
	"GET /api/v1/orgs/{orgID}/integrations",
	"GET /api/v1/orgs/{orgID}/integrations/{kind}",
	"GET /api/v1/orgs/{orgID}/invitations",
	"GET /api/v1/orgs/{orgID}/mcp-servers",
	"GET /api/v1/orgs/{orgID}/mcp-servers/{serverID}",
	"GET /api/v1/orgs/{orgID}/personal-mcp",
	"GET /api/v1/orgs/{orgID}/profiles",
	"GET /api/v1/orgs/{orgID}/profiles/{profileID}",
	"GET /api/v1/orgs/{orgID}/project-limit",
	"GET /api/v1/orgs/{orgID}/provider-default",
	"GET /api/v1/orgs/{orgID}/providers",
	"GET /api/v1/orgs/{orgID}/providers/{providerID}/models",
	"GET /api/v1/orgs/{orgID}/skills",
	"GET /api/v1/orgs/{orgID}/skills/{skillID}",
	"GET /api/v1/orgs/{orgID}/skills/{skillID}/bundle",
	"GET /api/v1/orgs/{orgID}/tokens",
	"GET /api/v1/orgs/{orgID}/workflows",
	"GET /api/v1/orgs/{orgID}/workflows/{workflowID}",
	"GET /api/v1/orgs/{orgID}/workflows/{workflowID}/export",
	"GET /api/v1/orgs/{orgID}/workflows/{workflowID}/links",
	"GET /api/v1/orgs/{orgID}/workflows/{workflowID}/steps",
	"GET /api/v1/orgs/{orgID}/workflows/{workflowID}/steps/{stepID}",
	"PATCH /api/v1/orgs/{orgID}",
	"PATCH /api/v1/orgs/{orgID}/mcp-servers/{serverID}",
	"PATCH /api/v1/orgs/{orgID}/mcp-servers/{serverID}/oauth-client",
	"PATCH /api/v1/orgs/{orgID}/providers/{providerID}",
	"PATCH /api/v1/orgs/{orgID}/workflows/{workflowID}",
	"PATCH /api/v1/orgs/{orgID}/workflows/{workflowID}/steps/{stepID}",
	"POST /api/v1/orgs/{orgID}/bindings",
	"POST /api/v1/orgs/{orgID}/email/test",
	"POST /api/v1/orgs/{orgID}/integrations/github/install",
	"POST /api/v1/orgs/{orgID}/invitations",
	"POST /api/v1/orgs/{orgID}/invitations/{invitationID}/resend",
	"POST /api/v1/orgs/{orgID}/mcp-servers",
	"POST /api/v1/orgs/{orgID}/mcp-servers/{serverID}/connect",
	"POST /api/v1/orgs/{orgID}/mcp-servers/{serverID}/disconnect",
	"POST /api/v1/orgs/{orgID}/mcp-servers/{serverID}/oauth/complete",
	"POST /api/v1/orgs/{orgID}/profiles",
	"POST /api/v1/orgs/{orgID}/projects",
	"POST /api/v1/orgs/{orgID}/providers",
	"POST /api/v1/orgs/{orgID}/skills",
	"POST /api/v1/orgs/{orgID}/tokens",
	"POST /api/v1/orgs/{orgID}/tokens/{tokenID}/rotate",
	"POST /api/v1/orgs/{orgID}/workflows",
	"POST /api/v1/orgs/{orgID}/workflows/import",
	"POST /api/v1/orgs/{orgID}/workflows/{workflowID}/links",
	"POST /api/v1/orgs/{orgID}/workflows/{workflowID}/steps",
	"PUT /api/v1/orgs/{orgID}/email",
	"PUT /api/v1/orgs/{orgID}/instructions",
	"PUT /api/v1/orgs/{orgID}/integrations/{kind}",
	"PUT /api/v1/orgs/{orgID}/personal-mcp",
	"PUT /api/v1/orgs/{orgID}/profiles/{profileID}",
	"PUT /api/v1/orgs/{orgID}/provider-default",
	"PUT /api/v1/orgs/{orgID}/skills/{skillID}/bundle",
	"PUT /api/v1/orgs/{orgID}/workflows/{workflowID}/steps/layout",
}

// TestGuardHidesInstallOrganizationFromEveryOrganizationRoute (IMM-2726):
// each organization route, with a stub handler that records a call, answers
// 404 for the install organization's id and never reaches the handler, for a
// global Admin and for a user holding Owner in the install domain, while the
// same route in an ordinary organization reaches it (the control).
func TestGuardHidesInstallOrganizationFromEveryOrganizationRoute(t *testing.T) {
	t.Parallel()
	for _, who := range []struct {
		name string
		bind func(e *db.Enforcer)
	}{
		{"admin", func(e *db.Enforcer) {
			if _, err := e.AddGroupingPolicy(testSub, db.AdminRole, db.Global); err != nil {
				t.Fatal(err)
			}
		}},
		{"install owner", func(e *db.Enforcer) {
			if _, err := e.AddGroupingPolicy(testSub, db.OrganizationOwnerRole, orgDomain(t, db.InstallOrganizationID)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(who.name, func(t *testing.T) {
			t.Parallel()
			e, err := db.NewMemoryEnforcer()
			if err != nil {
				t.Fatal(err)
			}
			who.bind(e)
			// The control: an ordinary organization the same subject owns.
			if _, err := e.AddGroupingPolicy(testSub, db.OrganizationOwnerRole, orgDomain(t, guardOrgA)); err != nil {
				t.Fatal(err)
			}
			r := NewRouter("t", "0").WithAuth(newMemStore(), CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}})
			calls := 0
			perm := InOrganization(Permission{Resource: Organizations, Verb: Read})
			for i, key := range installGuardedRoutes {
				method, path, _ := strings.Cut(key, " ")
				id := "stub" + string(rune('a'+i))
				var err error
				switch {
				case strings.Contains(path, "{providerID}"):
					err = Register(r, Operation{OperationID: id, Method: method, Path: path, Permission: perm},
						func(context.Context, *orgRouteProviderIn) (*struct{}, error) { calls++; return nil, nil })
				case strings.Contains(path, "{serverID}"):
					err = Register(r, Operation{OperationID: id, Method: method, Path: path, Permission: perm},
						func(context.Context, *orgRouteServerIn) (*struct{}, error) { calls++; return nil, nil })
				case strings.Contains(path, "{skillID}"):
					err = Register(r, Operation{OperationID: id, Method: method, Path: path, Permission: perm},
						func(context.Context, *orgRouteSkillIn) (*struct{}, error) { calls++; return nil, nil })
				case strings.Contains(path, "{tokenID}"):
					err = Register(r, Operation{OperationID: id, Method: method, Path: path, Permission: perm},
						func(context.Context, *orgRouteTokenIn) (*struct{}, error) { calls++; return nil, nil })
				case strings.Contains(path, "{invitationID}"):
					err = Register(r, Operation{OperationID: id, Method: method, Path: path, Permission: perm},
						func(context.Context, *orgRouteInvitationIn) (*struct{}, error) { calls++; return nil, nil })
				default:
					err = Register(r, Operation{OperationID: id, Method: method, Path: path, Permission: perm},
						func(context.Context, *orgRouteIn) (*struct{}, error) { calls++; return nil, nil })
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			h := mustBuild(t, r, zap.NewNop())
			fill := func(path, org string) string {
				p := strings.NewReplacer("{orgID}", org, "{providerID}", guardProjA, "{invitationID}", guardProjB, "{serverID}", guardProjA, "{skillID}", guardProjA, "{tokenID}", guardProjB).Replace(path)
				return p
			}
			for _, key := range installGuardedRoutes {
				method, path, _ := strings.Cut(key, " ")
				if rec := serve(t, h, method, fill(path, db.InstallOrganizationID)); rec.Code != http.StatusNotFound {
					t.Errorf("%s as %s for the install organization = %d %s, want 404", key, who.name, rec.Code, rec.Body)
				}
			}
			if calls != 0 {
				t.Errorf("a handler ran %d times for the install organization", calls)
			}
			for _, key := range installGuardedRoutes {
				method, path, _ := strings.Cut(key, " ")
				if rec := serve(t, h, method, fill(path, guardOrgA)); rec.Code >= 400 {
					t.Errorf("control %s for an ordinary organization = %d %s, want success", key, rec.Code, rec.Body)
				}
			}
			if calls != len(installGuardedRoutes) {
				t.Errorf("control reached %d handlers, want %d", calls, len(installGuardedRoutes))
			}
		})
	}
}

// TestRouteOrganizationRefusesInstall: the handler-side check behind the
// guard's, for a handler reached with the install id in scope anyway.
func TestRouteOrganizationRefusesInstall(t *testing.T) {
	t.Parallel()
	// A scope naming the install domain would pass the scope comparison.
	ctx := noteAuthScope(context.Background(), db.Scope{Organization: orgDomain(t, db.InstallOrganizationID)})
	if _, err := routeOrganization(ctx, db.InstallOrganizationID); err == nil {
		t.Error("routeOrganization accepted the install organization id")
	}
}

// TestInstallOrganizationSlugReserved: the install row's slug passes the
// organizations_slug_check regex, so the API refuses it: 422 on create,
// whether or not the row exists, never a 409 that would tell a user.
func TestInstallOrganizationSlugReserved(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	body := `{"slug":"` + db.InstallOrganizationSlug + `","name":"X"}`
	if rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath, body); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("create before the row exists = %d %s, want 422", rec.Code, rec.Body)
	}
	if _, err := rig.pool.Exec(context.Background(),
		`INSERT INTO organizations (id, slug, name, created_by, is_install) VALUES ($1, $2, 'Install', 'system', true)`,
		db.InstallOrganizationID, db.InstallOrganizationSlug); err != nil {
		t.Fatal(err)
	}
	if rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath, body); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("create after the row exists = %d %s, want 422", rec.Code, rec.Body)
	}
}
