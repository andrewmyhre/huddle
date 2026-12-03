package server

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

// TestProjectDeleteRemovesItsServiceAccount (IMM-2763): deleting a project
// deletes its ServiceAccount, named from the canonical id whatever case the
// path spells, and only its own.
func TestProjectDeleteRemovesItsServiceAccount(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acc := &fakeAccounts{}
	rig.projects.WithKubeAccounts(acc)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, ProjectsPath+"/"+strings.ToUpper(a.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s", rec.Code, rec.Body)
	}
	if len(acc.removed) != 1 || acc.removed[0] != a.ID {
		t.Errorf("removed %v, want exactly [%s]", acc.removed, a.ID)
	}
}

// TestProjectDeleteKeepsTheRowOnAFailedServiceAccountRemove: when deleting the
// ServiceAccount fails the row is kept and the answer is 503; the retry
// removes both.
func TestProjectDeleteKeepsTheRowOnAFailedServiceAccountRemove(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acc := &fakeAccounts{failDel: errors.New("apiserver down")}
	rig.projects.WithKubeAccounts(acc)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	path := ProjectsPath + "/" + a.ID
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, path, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("DELETE with the account delete down = %d %s, want 503", rec.Code, rec.Body)
	}
	if n := rig.projectRows(t, "a"); n != 1 {
		t.Fatalf("project rows after a failed delete = %d, want 1", n)
	}
	acc.mu.Lock()
	acc.failDel = nil
	acc.mu.Unlock()
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, path, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("retried DELETE = %d %s, want 204", rec.Code, rec.Body)
	}
	if n := rig.projectRows(t, "a"); n != 0 {
		t.Errorf("project rows after the retry = %d, want 0", n)
	}
}
