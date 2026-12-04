package server

import (
	"context"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// IMM-3041: a session's repository workspace and the list of repositories the
// harness clones into it.

func TestRepoClonesFoldersAreStableAndUnique(t *testing.T) {
	t.Parallel()
	got := repoClones([]string{"acme/api", "Other/API", "acme/web", "evil/.git", "acme/a b", "other/web", "x/web"})
	want := []RepoClone{
		{"acme/api", "/repos/api"},
		{"Other/API", "/repos/other-api"},
		{"acme/web", "/repos/web"},
		{"evil/.git", "/repos/evil-.git"},
		{"acme/a b", "/repos/acme-a b"},
		{"other/web", "/repos/other-web"},
		{"x/web", "/repos/x-web"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("repoClones =\n %+v\nwant\n %+v", got, want)
	}
	seen := map[string]bool{}
	for _, c := range got {
		if seen[c.Path] || strings.Contains(strings.TrimPrefix(c.Path, "/repos/"), "/") || strings.Contains(c.Path, "..") {
			t.Errorf("path %q is shared or leaves /repos", c.Path)
		}
		seen[c.Path] = true
	}
	if !reflect.DeepEqual(repoClones([]string{"acme/api", "acme/web"}), repoClones([]string{"acme/api", "acme/web"})) {
		t.Error("the same links give different folders")
	}
	if len(repoClones(nil)) != 0 {
		t.Error("no links gave clones")
	}
}

// Create and resume both carry the same clone list and the install setting's
// workspace, and the clone list names no credential.
// Kills: dropping the spec field (RepoWorkspace nil), dropping the env, and
// the token appearing in the clone list.
func TestLaunchCarriesTheRepoWorkspaceAndCloneList(t *testing.T) {
	t.Parallel()
	a := newAccessRig(t)
	rig := newConvAPIRig(t, nil)
	rig.api.WithGitHubAccess(a.acc)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	s := rig.launcher.all()
	if len(s) != 2 {
		t.Fatalf("launched %d harnesses, want 2", len(s))
	}
	want := `[{"repository":"acme/api","path":"/repos/api"},{"repository":"acme/web","path":"/repos/web"}]`
	for i, sp := range s {
		if got := sp.spec.Env[RepoClonesEnv]; got != want {
			t.Errorf("launch %d clone list = %s, want %s", i, got, want)
		}
		if strings.Contains(sp.spec.Env[RepoClonesEnv], "ghs_") {
			t.Errorf("launch %d clone list holds the token", i)
		}
		if w := sp.spec.RepoWorkspace; w == nil || w.Size != "10Gi" || w.Class != "" {
			t.Errorf("launch %d workspace = %+v, want the 10Gi default on the cluster default class", i, sp.spec.RepoWorkspace)
		}
	}
}

// A project with no linked repository gets no workspace and no clone list.
// Kills: creating the workspace for every project.
func TestNoLinksNoRepoWorkspace(t *testing.T) {
	t.Parallel()
	a := newAccessRig(t)
	a.q.links = nil
	rig := newConvAPIRig(t, nil)
	rig.api.WithGitHubAccess(a.acc)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	sp := rig.launcher.all()[0]
	if sp.spec.RepoWorkspace != nil {
		t.Errorf("workspace = %+v, want none", sp.spec.RepoWorkspace)
	}
	if _, ok := sp.spec.Env[RepoClonesEnv]; ok {
		t.Error("a project with no links got a clone list")
	}
}

// A failed token mint does not take the workspace away: the launch still has
// it and the clone list (the harness reports each clone it could not make), and
// has no token.
// Kills: returning an empty launch on a mint failure.
func TestMintFailureKeepsTheRepoWorkspace(t *testing.T) {
	t.Parallel()
	a := newAccessRig(t)
	a.fake.status = http.StatusBadGateway
	rig := newConvAPIRig(t, nil)
	rig.api.WithGitHubAccess(a.acc)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	sp := rig.launcher.all()[0]
	if sp.spec.RepoWorkspace == nil || sp.spec.Env[RepoClonesEnv] == "" {
		t.Errorf("workspace %+v, clone list %q: want both on a mint failure", sp.spec.RepoWorkspace, sp.spec.Env[RepoClonesEnv])
	}
	if sp.spec.Env[GitHubTokenEnv] != "" {
		t.Error("a failed mint left a token")
	}
}

// The install setting reaches the launch.
// Kills: ignoring repo_workspace_size / repo_workspace_class.
func TestRepoWorkspaceFollowsTheInstallSetting(t *testing.T) {
	t.Parallel()
	f := newMintFake(t)
	q := &fakeSessionQueries{row: installedRow(false), links: twoLinks()}
	acc := newGitHubSessionAccess(q, f.ghWith(t, map[string]any{"repo_workspace_size": "40Gi", "repo_workspace_class": "fast"}), f.srv.Client(), nil)
	l, _ := acc.access(context.Background(), sqlc.Project{})
	if l.workspace == nil || l.workspace.Size != "40Gi" || l.workspace.Class != "fast" {
		t.Errorf("workspace = %+v, want 40Gi on fast", l.workspace)
	}
}

type fakeRepoRemover struct {
	mu   sync.Mutex
	ids  []string
	fail error
}

func (f *fakeRepoRemover) RemoveSessionRepos(_ context.Context, ids []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids = append(f.ids, ids...)
	return f.fail
}

// Deleting a session removes its own workspace claim and those of the
// sessions below it, and no other session's; a failing remover does not fail
// the delete.
// Kills: not calling the remover, leaving out the descendants, removing a
// sibling's.
func TestSessionDeleteRemovesRepoWorkspaces(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.grantDelete()
	rem := &fakeRepoRemover{}
	rig.api.WithRepoWorkspaces(rem)
	parent, parentID := rig.seededSession(t, 0)
	child, childID := rig.seededSession(t, 0)
	grand, grandID := rig.seededSession(t, 0)
	sibling, siblingID := rig.seededSession(t, 0)
	for _, id := range []pgtype.UUID{parentID, childID, grandID} {
		rig.setStatus(id, SessionStopped)
	}
	rig.db.mu.Lock()
	for id, par := range map[pgtype.UUID]pgtype.UUID{childID: parentID, grandID: childID} {
		c := rig.db.convs[id]
		c.ParentSessionID = par
		rig.db.convs[id] = c
	}
	rig.db.mu.Unlock()
	rig.setStatus(siblingID, SessionStopped)

	if rec := rig.deleteConv(t, rig.project, parent); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body)
	}
	got := append([]string(nil), rem.ids...)
	sort.Strings(got)
	want := []string{parent, child, grand}
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("removed workspaces of %v, want %v (and not the sibling %s)", got, want, sibling)
	}

	rem2 := &fakeRepoRemover{fail: context.DeadlineExceeded}
	rig.api.WithRepoWorkspaces(rem2)
	if rec := rig.deleteConv(t, rig.project, sibling); rec.Code != http.StatusNoContent {
		t.Fatalf("delete with a failing remover = %d: %s", rec.Code, rec.Body)
	}
	if len(rem2.ids) != 1 || rem2.ids[0] != sibling {
		t.Errorf("remover saw %v, want [%s]", rem2.ids, sibling)
	}
}

func sendRepoClone(s *fakeLabSession, repo, path, status, reason string) {
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_RepoCloneReport{RepoCloneReport: &harnessv1.RepoCloneReport{Repository: repo, Path: path, Status: status, Reason: reason}}})
}

func (rig *convAPIRig) repoCloneEvents(id string) []string {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	var out []string
	for _, e := range rig.db.events[mustUUIDNoT(id)] {
		if e.Kind == "repo_clone" {
			out = append(out, string(e.Event))
		}
	}
	return out
}

// A repo_clone report is stored as an event of its own kind, with the
// session's credentials scrubbed from the reason; a malformed one is dropped.
// Kills: deleting the GetRepoCloneReport case (nothing stored), skipping the
// scrub (the secret survives), accepting any path or status.
func TestRepoCloneReportIsStoredScrubbed(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	c := rig.create(t, "go")
	s := rig.liveSession(t)
	secret := convSecret
	sendRepoClone(s, "acme/api", "/repos/api", "cloned", "")
	sendRepoClone(s, "acme/web", "/repos/web", "failed", "fatal: bad credentials "+secret+" in the url")
	sendRepoClone(s, "acme/x", "/etc/passwd", "cloned", "")
	sendRepoClone(s, "acme/x", "/repos/../etc", "cloned", "")
	sendRepoClone(s, "acme/x", "/repos/x", "exploded", "")
	sendRepoClone(s, "acme/x", "/repos/x", "Cloning", "")
	sendRepoClone(s, "acme/x", "/repos/x", "", "")
	sendRepoClone(s, "", "/repos/x", "cloned", "")
	rig.barrier(t, s, c.ID)
	got := rig.repoCloneEvents(c.ID)
	if len(got) != 2 {
		t.Fatalf("stored %d repo_clone events, want 2: %v", len(got), got)
	}
	if got[0] != `{"repo_clone":{"repository":"acme/api","path":"/repos/api","status":"cloned"}}` {
		t.Errorf("first event = %s", got[0])
	}
	if !strings.Contains(got[1], `"status":"failed"`) || !strings.Contains(got[1], "[redacted]") || strings.Contains(got[1], secret) {
		t.Errorf("failed event = %s", got[1])
	}
}

// A cloning report is progress (IMM-3043) and a retried clone keeps its reason
// (IMM-3044); a cloning report is stored ahead of its final one, in order.
// Kills: leaving `cloning` out of the allow-list (dropped), dropping the
// reason of a cloned report, scrubbing neither.
func TestRepoCloneProgressAndRetryNoteAreStored(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	c := rig.create(t, "go")
	s := rig.liveSession(t)
	sendRepoClone(s, "acme/api", "/repos/api", "cloning", "")
	sendRepoClone(s, "acme/api", "/repos/api", "cloned", "retried after an interrupted clone "+convSecret)
	rig.barrier(t, s, c.ID)
	got := rig.repoCloneEvents(c.ID)
	if len(got) != 2 {
		t.Fatalf("stored %d repo_clone events, want 2: %v", len(got), got)
	}
	if got[0] != `{"repo_clone":{"repository":"acme/api","path":"/repos/api","status":"cloning"}}` {
		t.Errorf("cloning event = %s", got[0])
	}
	if !strings.Contains(got[1], `"status":"cloned"`) || !strings.Contains(got[1], "retried after an interrupted clone") || strings.Contains(got[1], convSecret) {
		t.Errorf("cloned event = %s", got[1])
	}
}

type goneStore struct {
	sessionStore
	err error
}

func (s goneStore) GetSession(context.Context, pgtype.UUID) (sqlc.Session, error) {
	return sqlc.Session{}, s.err
}

// The launch's StillWanted answers from the store: a session row that is gone
// is not wanted, one that is there is, and no workspace stays none.
// Kills: StillWanted always true, or not set when the store can look up.
func TestRepoWorkspaceStillWantedFollowsTheSessionRow(t *testing.T) {
	t.Parallel()
	id := pgtype.UUID{Valid: true}
	if got := (&sessionRunner{store: goneStore{}}).repoWorkspaceFor(nil, id); got != nil {
		t.Errorf("no workspace became %+v", got)
	}
	w := &runtime.RepoWorkspace{Size: "10Gi"}
	gone := (&sessionRunner{store: goneStore{err: pgx.ErrNoRows}}).repoWorkspaceFor(w, id)
	if gone.StillWanted == nil || gone.StillWanted(context.Background()) {
		t.Error("a deleted session is still wanted")
	}
	there := (&sessionRunner{store: goneStore{}}).repoWorkspaceFor(w, id)
	if there.StillWanted == nil || !there.StillWanted(context.Background()) {
		t.Error("a live session is not wanted")
	}
	if w.StillWanted != nil {
		t.Error("the shared plan was changed")
	}
}
