package server

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db"
)

// The personal organization guards (IMM-2734, plan 3b) over the real
// database and enforcer, through the project rig: no organization-level
// binding or invitation, no removing the owner's Owner binding, and the name
// as the only thing a PATCH changes.

const subStray = "300000000000000000009" // a stale organization-level binding, never grantable now

// personalOrgRig makes organization "mine" personal to subAdmin (its creator
// and Owner), with a second Owner so the last-Owner rule cannot be what
// refuses an Unbind, and one project "web".
func personalOrgRig(t *testing.T) (*invitationRig, string) {
	t.Helper()
	rig := newInvitationRig(t)
	id := rig.createOrg(t, "mine")
	if _, err := rig.pool.Exec(context.Background(), `UPDATE organizations SET personal_owner = created_by WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	domain := orgDomain(t, id)
	for _, sub := range []string{subReaderA, subStray} {
		if _, err := rig.enforcer.AddGroupingPolicy(sub, db.OrganizationOwnerRole, domain); err != nil {
			t.Fatal(err)
		}
	}
	if rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/mine/projects", `{"slug":"web","name":"Web"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create project = %d %s", rec.Code, rec.Body)
	}
	return rig, domain
}

const noMembers = "a personal organization has no members besides its owner"

func TestPersonalOrganizationBindRefusesOrganizationLevel(t *testing.T) {
	t.Parallel()
	rig, domain := personalOrgRig(t)
	rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/mine/bindings", `{"subject":"`+subInvitee+`","role":"`+db.OrganizationAdminRole+`"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), noMembers) {
		t.Fatalf("org-level bind in a personal organization = %d %s, want 409 %q", rec.Code, rec.Body, noMembers)
	}
	if rig.holds(t, subInvitee, db.OrganizationAdminRole, domain) {
		t.Error("the refused bind wrote the binding")
	}
	// A project of it still takes members (plan 3g).
	rec = rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/mine/bindings", `{"subject":"`+subInvitee+`","role":"Contributor","project":"web"}`)
	if rec.Code != http.StatusCreated {
		t.Errorf("project-level bind in a personal organization = %d %s, want 201", rec.Code, rec.Body)
	}
	// A team organization is unaffected.
	rec = rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/acme/bindings", `{"subject":"`+subInvitee+`","role":"`+db.OrganizationAdminRole+`"}`)
	if rec.Code != http.StatusCreated {
		t.Errorf("org-level bind in a team organization = %d %s, want 201", rec.Code, rec.Body)
	}
}

func TestPersonalOrganizationUnbindRefusesTheOwnersOwnerBinding(t *testing.T) {
	t.Parallel()
	rig, domain := personalOrgRig(t)
	for _, caller := range []string{subAdmin, subReaderA} {
		rec := rig.do(t, caller, http.MethodDelete, OrganizationsPath+"/mine/bindings?subject="+subAdmin+"&role="+url.QueryEscape(db.OrganizationOwnerRole), "")
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "cannot be removed") {
			t.Fatalf("%s removing the owner's Owner binding = %d %s, want 409", caller, rec.Code, rec.Body)
		}
	}
	if !rig.holds(t, subAdmin, db.OrganizationOwnerRole, domain) {
		t.Fatal("the owner's Owner binding is gone")
	}
	// The owner's other roles there (stale ones) are removable: the pin is on Owner.
	if _, err := rig.enforcer.AddGroupingPolicy(subAdmin, db.OrganizationAdminRole, domain); err != nil {
		t.Fatal(err)
	}
	if rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/mine/bindings?subject="+subAdmin+"&role="+url.QueryEscape(db.OrganizationAdminRole), ""); rec.Code != http.StatusNoContent {
		t.Errorf("removing the owner's other role = %d %s, want 204", rec.Code, rec.Body)
	}
	// Another binding there (a stale one) is removable: only the owner's is pinned.
	rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/mine/bindings?subject="+subStray+"&role="+url.QueryEscape(db.OrganizationOwnerRole), "")
	if rec.Code != http.StatusNoContent {
		t.Errorf("removing another Owner binding = %d %s, want 204", rec.Code, rec.Body)
	}
}

func TestPersonalOrganizationInvitationRefusesOrganizationLevel(t *testing.T) {
	t.Parallel()
	rig, _ := personalOrgRig(t)
	rig.invite(t, subAdmin, "mine", `{"email":"`+inviteeMail+`","role":"`+db.OrganizationAdminRole+`"}`, http.StatusConflict)
	if n := rig.pendingRows(t); n != 0 {
		t.Errorf("%d invitations stored, want 0", n)
	}
	rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/mine/invitations", `{"email":"`+inviteeMail+`","role":"`+db.OrganizationAdminRole+`"}`)
	if !strings.Contains(rec.Body.String(), noMembers) {
		t.Errorf("body = %s, want %q", rec.Body, noMembers)
	}
	rig.invite(t, subAdmin, "mine", `{"email":"`+inviteeMail+`","role":"Contributor","project":"web"}`, http.StatusCreated)
}

func TestPersonalOrganizationPatchChangesTheNameOnly(t *testing.T) {
	t.Parallel()
	rig, _ := personalOrgRig(t)
	if rec := rig.do(t, subAdmin, http.MethodPatch, OrganizationsPath+"/mine", `{"name":"Renamed","slug":"other"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("PATCH with a slug = %d %s, want 422 (the body has the name only)", rec.Code, rec.Body)
	}
	rec := rig.do(t, subAdmin, http.MethodPatch, OrganizationsPath+"/mine", `{"name":"Renamed"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH = %d %s", rec.Code, rec.Body)
	}
	o := decodeOrg(t, rec.Body.Bytes())
	if o.Name != "Renamed" || o.Slug != "mine" || !o.Personal {
		t.Errorf("after PATCH: name %q slug %q personal %v, want Renamed, mine, true", o.Name, o.Slug, o.Personal)
	}
}
