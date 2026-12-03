package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"testing"
)

// members lists the project's members as user.
func (rig *partRig) members(t *testing.T, user string) (int, []string) {
	t.Helper()
	rec := rig.as(t, user, http.MethodGet, convPath(ProjectMembersPath, rig.project, ""), "")
	var out ProjectMembersOutput
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
	}
	ids := []string{}
	for _, m := range out.Body.Members {
		ids = append(ids, m.UserID)
	}
	return rec.Code, ids
}

// IMM-2607: the people the picker offers are exactly those the invite route
// accepts: bound, able to read the project's sessions, and a person.
func TestProjectMembersAreWhoCanBeInvited(t *testing.T) {
	rig := newPartRig(t)
	rig.authz.bound = []string{alice, bob, carol, "token:ci", ""}
	// dave is bound but holds nothing: not a member (the invite route says 422).
	code, got := rig.members(t, alice)
	if code != http.StatusOK {
		t.Fatalf("members = %d", code)
	}
	// Sorted, no token, no blank subject, no one who cannot read; pam the manager is a member.
	want := []string{alice, bob, carol, pam}
	if !slices.Equal(got, want) {
		t.Fatalf("members = %v, want %v", got, want)
	}
	// Every one is invitable; dave is not.
	id := rig.started(t)
	for _, u := range []string{bob, pam} {
		if rec := rig.invite(t, alice, id, u); rec.Code != http.StatusCreated {
			t.Errorf("invite listed member %s = %d, want 201", u, rec.Code)
		}
	}
	if rec := rig.invite(t, alice, id, dave); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("invite unlisted %s = %d, want 422", dave, rec.Code)
	}
}

func TestProjectMembersRefuseWhoCannotRead(t *testing.T) {
	rig := newPartRig(t)
	rig.authz.bound = []string{alice}
	// dave holds nothing in the project: the route's own guard answers 403.
	if code, _ := rig.members(t, dave); code != http.StatusForbidden {
		t.Errorf("members as a non-member = %d, want 403", code)
	}
	// A project token is refused even when its role reads sessions.
	secret := rig.mint(t, rig.project, "bot")
	rec := rig.doBearer(t, "Bearer "+secret, false, http.MethodGet, convPath(ProjectMembersPath, rig.project, ""), "")
	if rec.Code != http.StatusForbidden {
		t.Errorf("members as a token = %d, want 403: %s", rec.Code, rec.Body)
	}
}

func TestProjectMembersAnswerAtMostTheLookupLimit(t *testing.T) {
	rig := newPartRig(t)
	for i := 0; i < maxProjectMembers+5; i++ {
		rig.authz.bound = append(rig.authz.bound, "user-extra-"+strconv.Itoa(1000+i))
	}
	_, got := rig.members(t, alice)
	if len(got) != maxProjectMembers {
		t.Errorf("members = %d, want %d", len(got), maxProjectMembers)
	}
}

func TestProjectMembersWhenTheBindingsCannotBeRead(t *testing.T) {
	rig := newPartRig(t)
	rig.authz.listErr = errors.New("policy store down")
	code, _ := rig.members(t, alice)
	if code != http.StatusInternalServerError {
		t.Errorf("members = %d, want 500", code)
	}
}
