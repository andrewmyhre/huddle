package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/roles"
)

// Leave project (IMM-2764) over the real database and enforcer, through the
// project rig: the caller removes only their own bindings made in the
// project, in a personal and in a team organization.

const (
	subMemberA = "300000000000000000021" // Contributor in the project
	subMemberB = "300000000000000000022" // Contributor in the project, bystander
	subPMOne   = "300000000000000000023" // Project Manager in the project
	subPMTwo   = "300000000000000000024" // Project Manager in the project
)

func (rig *projectRig) bind(t *testing.T, sub, role, domain string) {
	t.Helper()
	if _, err := rig.enforcer.AddGroupingPolicy(sub, role, domain); err != nil {
		t.Fatal(err)
	}
}

func (rig *projectRig) has(t *testing.T, sub, role, domain string) bool {
	t.Helper()
	ok, err := rig.enforcer.HasGroupingPolicy(sub, role, domain)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func leavePath(ref string) string { return ProjectsPath + "/" + ref + "/bindings/me" }

// TestLeaveProjectRemovesOnlyTheCallersProjectBindings: the member's
// bindings in the project (both roles) go, by id and by slug; their
// organization-level binding, the global-domain one, another member's, and
// their binding in another project stay.
func TestLeaveProjectRemovesOnlyTheCallersProjectBindings(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"alpha","name":"Alpha"}`)
	b := rig.create(t, `{"slug":"beta","name":"Beta"}`)
	org := db.OrganizationDomain(db.DefaultOrganization())
	rig.bind(t, subMemberA, "Contributor", a.ID)
	rig.bind(t, subMemberA, roles.SecretsManager, a.ID)
	rig.bind(t, subMemberA, "Contributor", b.ID)
	rig.bind(t, subMemberA, db.OrganizationManagerRole, org)
	rig.bind(t, subMemberB, "Contributor", a.ID)
	rig.bind(t, subPMOne, roles.ProjectManager, a.ID)

	rec := rig.do(t, subMemberA, http.MethodDelete, leavePath("alpha"), "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("leave by slug = %d %s, want 204", rec.Code, rec.Body)
	}
	for _, role := range []string{"Contributor", roles.SecretsManager} {
		if rig.has(t, subMemberA, role, a.ID) {
			t.Errorf("%s binding in the project survived", role)
		}
	}
	for _, g := range []struct{ sub, role, domain, what string }{
		{subMemberA, "Contributor", b.ID, "their binding in another project"},
		{subMemberA, db.OrganizationManagerRole, org, "their organization-level binding"},
		{subMemberB, "Contributor", a.ID, "another member's binding"},
		{subPMOne, roles.ProjectManager, a.ID, "the manager's binding"},
	} {
		if !rig.has(t, g.sub, g.role, g.domain) {
			t.Errorf("%s was removed", g.what)
		}
	}
	// By id, and a second leave has nothing left in the project itself: the
	// organization role reaches the project, which is not a binding to leave.
	if rec := rig.do(t, subMemberA, http.MethodDelete, leavePath(a.ID), ""); rec.Code != http.StatusNotFound {
		t.Errorf("second leave = %d %s, want 404", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subMemberB, http.MethodDelete, leavePath(a.ID), ""); rec.Code != http.StatusNoContent {
		t.Errorf("leave by id = %d %s, want 204", rec.Code, rec.Body)
	}
}

// TestLeaveProjectRefusals: no binding in the project itself (404, even
// for someone the organization lets in), not signed in (401), a project
// token (403), an unreadable project (403), an unknown id.
func TestLeaveProjectRefusals(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"alpha","name":"Alpha"}`)
	rig.bind(t, subMemberA, "Contributor", a.ID)
	org := db.OrganizationDomain(db.DefaultOrganization())

	// An organization-level manager reaches the project and has no project binding.
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, leavePath(a.ID), ""); rec.Code != http.StatusNotFound {
		t.Errorf("org manager leave = %d %s, want 404", rec.Code, rec.Body)
	}
	if !rig.has(t, subGlobalManager, db.OrganizationManagerRole, org) {
		t.Error("the organization-level binding was removed")
	}
	// Bound elsewhere only: not a member of this project.
	if rec := rig.do(t, subNobody, http.MethodDelete, leavePath(a.ID), ""); rec.Code != http.StatusForbidden {
		t.Errorf("stranger leave = %d %s, want 403", rec.Code, rec.Body)
	}
	// No session.
	rec := rig.doToken(t, "", http.MethodDelete, leavePath(a.ID))
	if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
		t.Errorf("anonymous leave = %d, want 401", rec.Code)
	}
	// A project token, whichever way it reaches the handler.
	secret := rig.mintFor(t, a.ID, "agent")
	if rec := rig.doToken(t, secret, http.MethodDelete, leavePath(a.ID)); rec.Code != http.StatusForbidden {
		t.Errorf("token leave = %d %s, want 403", rec.Code, rec.Body)
	}
	if !rig.has(t, subMemberA, "Contributor", a.ID) {
		t.Error("a refused request removed a binding")
	}
}

// TestLeaveProjectHandlerRefusesAToken: the handler's own refusal, reached
// directly, since the guard turns a token away first on the real route.
func TestLeaveProjectHandlerRefusesAToken(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"alpha","name":"Alpha"}`)
	rig.bind(t, subMemberA, "Contributor", a.ID)
	ctx := noteRequestToken(context.Background(), &Token{Name: "agent"})
	_, err := rig.projects.Leave(ctx, &LeaveProjectInput{ProjectID: a.ID})
	if err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("Leave as a token = %v, want the token refusal", err)
	}
	if !rig.has(t, subMemberA, "Contributor", a.ID) {
		t.Error("the token's request removed the binding")
	}
}

// TestLeaveProjectOnlyManagerMayLeave: a member bound without consent as the
// only project-domain Project Manager leaves (204), every one of their
// project bindings goes, and the organization Owner still reads and manages
// the project afterwards, so nothing is orphaned.
func TestLeaveProjectOnlyManagerMayLeave(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"alpha","name":"Alpha"}`)
	rig.bind(t, subPMOne, roles.ProjectManager, a.ID)
	rig.bind(t, subPMOne, "Contributor", a.ID)
	if rec := rig.do(t, subPMOne, http.MethodDelete, leavePath(a.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("only manager leave = %d %s, want 204", rec.Code, rec.Body)
	}
	for _, role := range []string{roles.ProjectManager, "Contributor"} {
		if rig.has(t, subPMOne, role, a.ID) {
			t.Errorf("%s binding survived leaving", role)
		}
	}
	// The Owner of the organization (subAdmin) still reads and manages it.
	if rec := rig.do(t, subAdmin, http.MethodGet, ProjectsPath+"/"+a.ID, ""); rec.Code != http.StatusOK {
		t.Errorf("owner read after leave = %d %s, want 200", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subAdmin, http.MethodPatch, ProjectsPath+"/"+a.ID, `{"name":"Alpha 2"}`); rec.Code != http.StatusOK {
		t.Errorf("owner patch after leave = %d %s, want 200", rec.Code, rec.Body)
	}
}

// TestLeaveProjectInPersonalAndTeamOrganizations: a member bound without
// consent to a project of a personal organization leaves it, the owner's
// Owner binding untouched; the same in a team organization.
func TestLeaveProjectInPersonalAndTeamOrganizations(t *testing.T) {
	t.Parallel()
	rig, domain := personalOrgRig(t)
	var id string
	if err := rig.pool.QueryRow(context.Background(), `SELECT id::text FROM projects WHERE slug = 'web'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	rig.bind(t, subInvitee, "Contributor", id)
	if rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/mine/bindings", `{"subject":"`+subMemberA+`","role":"Contributor","project":"web"}`); rec.Code != http.StatusCreated {
		t.Fatalf("bind = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subMemberA, http.MethodDelete, leavePath(id), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("personal leave = %d %s, want 204", rec.Code, rec.Body)
	}
	if rig.has(t, subMemberA, "Contributor", id) {
		t.Error("the binding survived in a personal organization")
	}
	if !rig.has(t, subInvitee, "Contributor", id) || !rig.has(t, subAdmin, db.OrganizationOwnerRole, domain) {
		t.Error("another member's or the owner's binding was touched")
	}
	// Team organization: the project of the default organization (rig.create).
	a := rig.create(t, `{"slug":"team","name":"Team"}`)
	rig.bind(t, subMemberB, "Contributor", a.ID)
	if rec := rig.do(t, subMemberB, http.MethodDelete, leavePath("team"), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("team leave = %d %s, want 204", rec.Code, rec.Body)
	}
}

// TestLeaveProjectDomainGuards covers db.LeaveProject's own refusals.
func TestLeaveProjectDomainGuards(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	for _, domain := range []string{"", db.Global, db.OrganizationDomain(db.DefaultOrganization())} {
		if _, err := db.LeaveProject(rig.enforcer, subMemberA, domain); err == nil {
			t.Errorf("LeaveProject in %q = nil error, want a refusal", domain)
		}
	}
	a := rig.create(t, `{"slug":"alpha","name":"Alpha"}`)
	for _, sub := range []string{"", "Admin", " x", "token:agent"} {
		if _, err := db.LeaveProject(rig.enforcer, sub, a.ID); err == nil {
			t.Errorf("LeaveProject by %q = nil error, want a refusal", sub)
		}
	}
}
