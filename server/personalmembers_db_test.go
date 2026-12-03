package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/settings"
)

// Personal project members (IMM-2739, plan 3g) over the real database and
// enforcer: an invitation to a project of a personal organization converts at
// sign-in into a project binding, and that binding gives the member the
// project and nothing of the organization. The invite-only gate does not count
// it (IMM-2735), so it never opens the door.

// personalMemberRig is personalOrgRig plus a second project "private" the
// member is not bound in, and the Contributor invitation of subInvitee to
// "web", converted as at sign-in.
func personalMemberRig(t *testing.T) (*invitationRig, Invitations) {
	t.Helper()
	rig, _ := personalOrgRig(t)
	if rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/mine/projects", `{"slug":"private","name":"Private"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create project private = %d %s", rec.Code, rec.Body)
	}
	rig.invite(t, subAdmin, "mine", `{"email":"`+inviteeMail+`","role":"Contributor","project":"web"}`, http.StatusCreated)
	conv := rig.converter()
	n, err := conv.ConvertInvitations(context.Background(), subInvitee, inviteeMail)
	if err != nil || n != 1 {
		t.Fatalf("ConvertInvitations = %d, %v; want 1, nil", n, err)
	}
	return rig, conv
}

// memberRig serves the routes a member of a personal project can reach, with
// signed-in sessions for the invitee, over the rig's own database and
// enforcer, so what the invitee may do is decided by the real bindings.
type memberRig struct {
	*invitationRig
	h http.Handler
}

func newMemberRig(t *testing.T, rig *invitationRig) *memberRig {
	t.Helper()
	store := newMemStore()
	for _, sub := range []string{subAdmin, subInvitee} {
		store.data[sessionFor(sub)] = map[string]string{sessionSub: sub, sessionName: "n", sessionEmail: "e@example.com", sessionAvatar: ""}
	}
	authz := CasbinAuthorizer{Enforcer: rig.enforcer, Personal: db.NoPersonalDomains{}}
	r := NewRouter("t", "0").WithAuth(store, authz).WithProjectSlugs(sqlc.New(rig.pool)).WithProjectOrganizations(sqlc.New(rig.pool)).WithOrganizationSlugs(sqlc.New(rig.pool))
	inOrg := func(res Resource, v Verb) Permission { return InOrganization(Permission{Resource: res, Verb: v}) }
	orgs := NewOrganizationAPI(db.OrganizationStore{Queries: sqlc.New(rig.pool), Pool: rig.pool}, authz, rig.orgBindings, nil).WithProjectDeleter(rig.projects)
	instr := NewOrganizationInstructionAPI(rig.pool, nil)
	sessions := &SessionAPI{q: sqlc.New(rig.pool), log: zap.NewNop()}
	sessions.activity.Authorizer = authz
	for _, err := range []error{
		Register(r, op(http.MethodGet, OrganizationsPath, Authenticated), orgs.List),
		Register(r, op(http.MethodGet, OrganizationPath, inOrg(Organizations, Read)), orgs.Get),
		Register(r, op(http.MethodPatch, OrganizationPath, inOrg(Organizations, Patch)), orgs.Patch),
		Register(r, op(http.MethodDelete, OrganizationPath, inOrg(Organizations, Delete)), orgs.Delete),
		Register(r, Operation{OperationID: "create-organization-project", Method: http.MethodPost, Path: OrganizationProjectsPath,
			Permission: inOrg(Projects, Create), DefaultStatus: http.StatusCreated}, rig.projects.CreateInOrganization),
		Register(r, Operation{OperationID: "bind", Method: http.MethodPost, Path: OrganizationBindingsPath,
			Permission: inOrg(RoleBindingsResource, Create), DefaultStatus: http.StatusCreated}, orgs.Bind),
		Register(r, op(http.MethodGet, OrganizationBindingsPath, inOrg(RoleBindingsResource, Read)), orgs.ListBindings),
		Register(r, Operation{OperationID: "create-invitation", Method: http.MethodPost, Path: OrganizationInvitationsPath,
			Permission: inOrg(RoleBindingsResource, Create), DefaultStatus: http.StatusCreated}, rig.invitations.Create),
		Register(r, op(http.MethodGet, OrganizationInvitationsPath, inOrg(RoleBindingsResource, Read)), rig.invitations.List),
		Register(r, op(http.MethodGet, OrganizationProvidersPath, inOrg(Providers, Read)), rig.providers.OrgList),
		Register(r, Operation{OperationID: "create-organization-provider", Method: http.MethodPost, Path: OrganizationProvidersPath,
			Permission: inOrg(Providers, Create), DefaultStatus: http.StatusCreated}, rig.providers.OrgCreate),
		Register(r, op(http.MethodGet, OrganizationInstructionsPath, inOrg(Organizations, Read)), instr.Get),
		Register(r, op(http.MethodPut, OrganizationInstructionsPath, inOrg(Organizations, Patch)), instr.Set),
		Register(r, Operation{OperationID: "invite", Method: http.MethodPost, Path: ConversationParticipantsPath,
			Permission: InProject(Permission{Resource: AgentMessages, Verb: Create}), DefaultStatus: http.StatusCreated}, sessions.InviteParticipant),
		Register(r, op(http.MethodGet, ProjectsPath, Authenticated), rig.projects.List),
		Register(r, op(http.MethodGet, ProjectPath, InProject(Permission{Resource: Projects, Verb: Read})), rig.projects.Get),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return &memberRig{invitationRig: rig, h: mustBuild(t, r, nil)}
}

func (m *memberRig) as(t *testing.T, sub, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(sub)})
	m.h.ServeHTTP(rec, req)
	return rec
}

// visibleProjects is the slugs GET /api/v1/projects lists for sub.
func (m *memberRig) visibleProjects(t *testing.T, sub string) []string {
	t.Helper()
	rec := m.as(t, sub, http.MethodGet, ProjectsPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET projects as %s = %d %s", sub, rec.Code, rec.Body)
	}
	var out struct {
		Projects []struct {
			Slug         string `json:"slug"`
			Organization string `json:"organization_id"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	var slugs []string
	for _, p := range out.Projects {
		slugs = append(slugs, p.Slug)
	}
	sort.Strings(slugs)
	return slugs
}

func TestPersonalProjectInvitationConvertsToAProjectBinding(t *testing.T) {
	t.Parallel()
	rig, _ := personalMemberRig(t)
	var web string
	if err := rig.pool.QueryRow(context.Background(), `SELECT id::text FROM projects WHERE slug = 'web'`).Scan(&web); err != nil {
		t.Fatal(err)
	}
	if !rig.holds(t, subInvitee, "Contributor", web) {
		t.Error("the invitee has no Contributor binding in the project's domain")
	}
	var orgID string
	if err := rig.pool.QueryRow(context.Background(), `SELECT id::text FROM organizations WHERE slug = 'mine'`).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"Contributor", db.OrganizationAdminRole, db.OrganizationOwnerRole} {
		if rig.holds(t, subInvitee, role, orgDomain(t, orgID)) {
			t.Errorf("the invitee holds %s in the personal organization's own domain", role)
		}
	}
}

// TestPersonalMemberSeesTheOrganizationButNoneOfItsSettings is the member's
// view: the organization is listed with personal: true and its owner as created_by,
// their one project is listed and the owner's other project is not, and every
// organization-level read or write is refused.
func TestPersonalMemberSeesTheOrganizationButNoneOfItsSettings(t *testing.T) {
	t.Parallel()
	base, _ := personalMemberRig(t)
	rig := newMemberRig(t, base)

	rec := rig.as(t, subInvitee, http.MethodGet, OrganizationsPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET orgs = %d %s", rec.Code, rec.Body)
	}
	var list struct {
		Organizations []Organization `json:"organizations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	var mine *Organization
	for i, o := range list.Organizations {
		if o.Slug == "mine" {
			mine = &list.Organizations[i]
		}
		if o.Slug == "acme" {
			t.Errorf("the member sees acme, an organization they hold nothing in")
		}
	}
	if mine == nil {
		t.Fatalf("the member does not see the personal organization: %s", rec.Body)
	}
	if !mine.Personal {
		t.Error("personal = false for the personal organization")
	}
	// The owner is shown to the member (IMM-2737): the switcher names the organization "<owner>'s projects".
	if mine.CreatedBy != subAdmin {
		t.Errorf("created_by = %q, want the owner %q, shown to a member of a personal organization", mine.CreatedBy, subAdmin)
	}

	if got := rig.visibleProjects(t, subInvitee); len(got) != 1 || got[0] != "web" {
		t.Errorf("the member's projects = %v, want [web] only", got)
	}
	if got := rig.visibleProjects(t, subAdmin); len(got) < 2 {
		t.Errorf("control: the owner's projects = %v, want at least web and private", got)
	}

	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/projects", `{"slug":"mine2","name":"Mine"}`},
		{http.MethodGet, "/bindings", ""},
		{http.MethodPost, "/bindings", `{"subject":"` + subInvitee + `","role":"Contributor","project":"private"}`},
		{http.MethodGet, "/invitations", ""},
		{http.MethodGet, "/providers", ""},
		{http.MethodPost, "/providers", `{"name":"mine","base_url":"https://example.com","api_key":"k"}`},
		{http.MethodGet, "/instructions", ""},
		{http.MethodPut, "/instructions", `{"text":"hello"}`},
		{http.MethodPost, "/invitations", `{"email":"x@example.com","role":"Contributor","project":"web"}`},
		{http.MethodPatch, "", `{"name":"Mine now"}`},
		{http.MethodDelete, "", ""},
	} {
		rec := rig.as(t, subInvitee, c.method, OrganizationsPath+"/mine"+c.path, c.body)
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Errorf("member %s /orgs/mine%s = %d %s, want 403 or 404", c.method, c.path, rec.Code, rec.Body)
		}
	}
	var private string
	if err := rig.pool.QueryRow(context.Background(), `SELECT id::text FROM projects WHERE slug = 'private'`).Scan(&private); err != nil {
		t.Fatal(err)
	}
	if rec := rig.as(t, subInvitee, http.MethodGet, ProjectsPath+"/"+private, ""); rec.Code == http.StatusOK {
		t.Errorf("the member reads the project they are not bound in: %s", rec.Body)
	}
	if rec := rig.as(t, subAdmin, http.MethodGet, ProjectsPath+"/"+private, ""); rec.Code != http.StatusOK {
		t.Errorf("control: the owner reads private = %d", rec.Code)
	}
}

// TestPersonalProjectInvitationNeverOpensTheInviteOnlyGate runs the real
// invitation, conversion and gate with the real personal-domain finder: a
// person invited only to a personal project is refused at sign-in, though the
// binding was made; one who also holds a team binding is let in.
func TestPersonalProjectInvitationNeverOpensTheInviteOnlyGate(t *testing.T) {
	t.Parallel()
	rig, _ := personalMemberRig(t)
	store := db.OrganizationStore{Queries: sqlc.New(rig.pool), Pool: rig.pool}
	authz := CasbinAuthorizer{Enforcer: rig.enforcer, Personal: store}
	conv := Invitations{Store: sqlc.New(rig.pool), Bindings: authz, Now: rig.clock.Now}

	// The invitee's invitation was already converted by the rig; add a second
	// person invited the same way and run the gate, which converts at sign-in.
	rig.invite(t, subAdmin, "mine", `{"email":"second@example.com","role":"Contributor","project":"web"}`, http.StatusCreated)
	const second = "300000000000000000077"
	g := NewSignInGate(authz, nil).WithSignup(settings.SignupInviteOnly).WithInvitations(conv)
	if got := gateStatus(g, second, "second@example.com"); got != http.StatusForbidden {
		t.Errorf("invite-only sign-in with only a personal project invitation = %d, want 403", got)
	}
	var web string
	if err := rig.pool.QueryRow(context.Background(), `SELECT id::text FROM projects WHERE slug = 'web'`).Scan(&web); err != nil {
		t.Fatal(err)
	}
	if !rig.holds(t, second, "Contributor", web) {
		t.Error("control: the conversion did not make the personal project binding, so the refusal proves nothing")
	}
	// The earlier member is refused the same way on a later sign-in.
	if got := gateStatus(g, subInvitee, inviteeMail); got != http.StatusForbidden {
		t.Errorf("invite-only sign-in of an existing personal project member = %d, want 403", got)
	}
	// Open mode lets them in.
	open := NewSignInGate(authz, nil).WithSignup(settings.SignupOpen)
	if got := gateStatus(open, second, ""); got != 0 {
		t.Errorf("open sign-in = %d, want 0", got)
	}
	// A team invitation as well: let in.
	rig.invite(t, subInvAdmin, "acme", `{"email":"third@example.com","role":"Contributor"}`, http.StatusCreated)
	rig.invite(t, subAdmin, "mine", `{"email":"third@example.com","role":"Contributor","project":"web"}`, http.StatusCreated)
	if got := gateStatus(g, "300000000000000000078", "third@example.com"); got != 0 {
		t.Errorf("invite-only sign-in with a team invitation too = %d, want 0", got)
	}
}

// TestPersonalContributorBoundThroughTheRouteCanBeInvitedToASession is the
// real-database form of the Participants tab's two calls (IMM-2739): the
// owner binds a person as Contributor in a personal project through the bind
// route, then invites them to a session there, and the second call succeeds.
// Before the first, the same invitation is refused: only members can join.
func TestPersonalContributorBoundThroughTheRouteCanBeInvitedToASession(t *testing.T) {
	t.Parallel()
	base, _ := personalOrgRig(t)
	rig := newMemberRig(t, base)
	var web string
	if err := rig.pool.QueryRow(context.Background(), `SELECT id::text FROM projects WHERE slug = 'web'`).Scan(&web); err != nil {
		t.Fatal(err)
	}
	var session string
	if err := rig.pool.QueryRow(context.Background(), `INSERT INTO sessions (id, project_id, created_by, harness_kind, provider_name, model, status)
		VALUES (gen_random_uuid(), $1, $2, 'claude', 'p', 'm', 'idle') RETURNING id::text`, web, subAdmin).Scan(&session); err != nil {
		t.Fatal(err)
	}
	invite := ProjectsPath + "/" + web + "/conversations/" + session + "/participants"
	body := `{"user_id":"` + subInvitee + `"}`
	if rec := rig.as(t, subAdmin, http.MethodPost, invite, body); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invite before binding = %d %s, want 422 (not a member)", rec.Code, rec.Body)
	}
	if rec := rig.as(t, subAdmin, http.MethodPost, OrganizationsPath+"/mine/bindings", `{"subject":"`+subInvitee+`","role":"Contributor","project":"web"}`); rec.Code != http.StatusCreated {
		t.Fatalf("bind = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.as(t, subAdmin, http.MethodPost, invite, body); rec.Code != http.StatusCreated {
		t.Fatalf("invite after binding = %d %s, want 201", rec.Code, rec.Body)
	}
}
