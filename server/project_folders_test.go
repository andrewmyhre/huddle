package server

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// seq records, in order, which delete step ran, across the three fakes.
func (rig *projectRig) seq() *[]string {
	var out []string
	rig.runs.onStop = func() { out = append(out, "stop") }
	rig.volumes.onRemove = func() { out = append(out, "claims") }
	rig.folders.onRemove = func() { out = append(out, "folder") }
	return &out
}

// TestProjectCreateDoesNotCallTheBroker (IMM-2425): the NFS provisioner makes
// project-<id>-files with the files claim, so create touches only the claims.
func TestProjectCreateDoesNotCallTheBroker(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	if len(rig.folders.removes) != 0 || len(rig.runs.stops) != 0 {
		t.Errorf("create called the broker %v or stopped %v", rig.folders.removes, rig.runs.stops)
	}
	if len(rig.volumes.of(a.ID)) != 2 {
		t.Errorf("claims = %v, want both", rig.volumes.of(a.ID))
	}
}

// TestProjectDeleteStopsThenClaimsThenFolder: delete stops the project's
// running sessions first, removes the claims, then the folder via the
// broker, then the row, and touches only its own project.
func TestProjectDeleteStopsThenClaimsThenFolder(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	b := rig.create(t, `{"slug":"b","name":"B"}`)
	rig.folders.add(a.ID)
	rig.folders.add(b.ID)
	seq := rig.seq()
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, ProjectsPath+"/"+a.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s", rec.Code, rec.Body)
	}
	if want := []string{"stop", "claims", "folder"}; !reflect.DeepEqual(*seq, want) {
		t.Errorf("steps = %v, want %v", *seq, want)
	}
	if !reflect.DeepEqual(rig.runs.stops, []string{a.ID}) || !reflect.DeepEqual(rig.folders.removes, []string{a.ID}) {
		t.Errorf("stops %v, folder removes %v, want only %s", rig.runs.stops, rig.folders.removes, a.ID)
	}
	if rig.folders.has(a.ID) || !rig.folders.has(b.ID) || rig.projectRows(t, "a") != 0 || rig.projectRows(t, "b") != 1 {
		t.Error("delete touched the wrong project or left a's folder or row")
	}
	// The deleting mark ends with the delete (IMM-2446).
	if !reflect.DeepEqual(rig.runs.ends, []string{a.ID}) || !reflect.DeepEqual(rig.runs.endDeleted, []bool{true}) {
		t.Errorf("EndProjectDelete calls = %v deleted=%v, want only %s, deleted", rig.runs.ends, rig.runs.endDeleted, a.ID)
	}
}

// TestProjectDeleteKeepsTheRowWhenStoppingFails: nothing is removed under a
// live pod: no claims, no folder, row kept, 503; a retry converges.
func TestProjectDeleteKeepsTheRowWhenStoppingFails(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	rig.runs.fail = true
	path := ProjectsPath + "/" + a.ID
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, path, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("DELETE = %d %s, want 503", rec.Code, rec.Body)
	}
	if len(rig.volumes.removes) != 0 || len(rig.folders.removes) != 0 || rig.projectRows(t, "a") != 1 || len(rig.volumes.of(a.ID)) != 2 {
		t.Errorf("after a failed stop: claim removes %v, folder removes %v, rows %d, claims %v; want nothing touched",
			rig.volumes.removes, rig.folders.removes, rig.projectRows(t, "a"), rig.volumes.of(a.ID))
	}
	// A failed delete ends the mark too, so the project launches again.
	if !reflect.DeepEqual(rig.runs.ends, []string{a.ID}) || !reflect.DeepEqual(rig.runs.endDeleted, []bool{false}) {
		t.Errorf("EndProjectDelete calls after a failed delete = %v deleted=%v, want one for %s, not deleted", rig.runs.ends, rig.runs.endDeleted, a.ID)
	}
	rig.runs.fail = false
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, path, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("retried DELETE = %d %s", rec.Code, rec.Body)
	}
}

// TestProjectDeleteKeepsTheRowWhenTheBrokerFails: the claims are already gone
// (their removal is idempotent), the folder failure keeps the row and answers
// 503, and a retry removes the folder and the row.
func TestProjectDeleteKeepsTheRowWhenTheBrokerFails(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	rig.folders.add(a.ID)
	path := ProjectsPath + "/" + a.ID
	rig.folders.set(true, &brokerclient.Error{Kind: brokerclient.ErrBusy, Status: 503})
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, path, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("DELETE with the broker down = %d %s, want 503", rec.Code, rec.Body)
	}
	if rig.projectRows(t, "a") != 1 || !rig.folders.has(a.ID) {
		t.Errorf("rows %d, folder kept %v; want the row and folder kept", rig.projectRows(t, "a"), rig.folders.has(a.ID))
	}
	rig.folders.set(false, nil)
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, path, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("retried DELETE = %d %s, want 204", rec.Code, rec.Body)
	}
	if rig.projectRows(t, "a") != 0 || rig.folders.has(a.ID) || rig.volumes.total() != 0 {
		t.Error("after the retry something is left")
	}
}

// TestProjectDeleteNamesABrokerConflict: a 409 from the broker is a 409 the
// operator can act on, not a retryable 503, and the row is kept.
func TestProjectDeleteNamesABrokerConflict(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	rig.folders.set(true, &brokerclient.Error{Kind: brokerclient.ErrConflict, Status: 409, Message: "not a directory"})
	rec := rig.do(t, subGlobalManager, http.MethodDelete, ProjectsPath+"/"+a.ID, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("DELETE = %d %s, want 409", rec.Code, rec.Body)
	}
	if rig.projectRows(t, "a") != 1 {
		t.Error("the row was deleted")
	}
}

// TestProjectDeleteOfAMissingProjectNeverReachesTheBroker.
func TestProjectDeleteOfAMissingProjectNeverReachesTheBroker(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, ProjectsPath+"/"+a.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s", rec.Code, rec.Body)
	}
	stops, removes := len(rig.runs.stops), len(rig.folders.removes)
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, ProjectsPath+"/"+a.ID, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("second DELETE = %d %s, want 403", rec.Code, rec.Body)
	}
	if len(rig.runs.stops) != stops || len(rig.folders.removes) != removes {
		t.Error("DELETE of a missing project stopped runs or called the broker")
	}
}

// TestProjectsWithoutABrokerSkipItAndNothingElseChanges: with no broker
// wired (HUDDLE_FILES_BROKER_URL unset) delete answers as before.
func TestProjectsWithoutABrokerSkipItAndNothingElseChanges(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	rig.projects.WithFiles(nil)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, ProjectsPath+"/"+a.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s", rec.Code, rec.Body)
	}
	if len(rig.folders.removes) != 0 {
		t.Errorf("broker saw Remove %v with no broker wired", rig.folders.removes)
	}
	if rig.volumes.total() != 0 || rig.projectRows(t, "a") != 0 {
		t.Error("delete left claims or a row")
	}
}
