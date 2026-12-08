package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/andrewmyhre/huddle/volumes"
)

// IMM-3136: the repository workspace sweep, over memConvDB and a fake claim
// lister and remover. The released mark's SQL is tested against Postgres in
// db/session_repos_released_test.go.

// MarkSessionReposReleased mirrors the query: a session that is gone, running
// or queued records nothing.
func (m *memConvDB) MarkSessionReposReleased(_ context.Context, id pgtype.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.convs[id]
	if !ok || sessionInFlightStatus(c.Status) {
		return nil
	}
	if m.released == nil {
		m.released = map[pgtype.UUID]time.Time{}
	}
	m.released[id] = time.Now()
	return nil
}

func (m *memConvDB) ClearSessionReposReleased(_ context.Context, id pgtype.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.released, id)
	return nil
}

func (m *memConvDB) GetSessionReposReleased(_ context.Context, id pgtype.UUID) (pgtype.Timestamptz, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.released[id]
	if !ok {
		return pgtype.Timestamptz{}, pgx.ErrNoRows
	}
	return pgtype.Timestamptz{Time: t, Valid: true}, nil
}

type fakeRepoLister struct {
	mu     sync.Mutex
	claims []volumes.SessionRepoClaim
	err    error
}

func (f *fakeRepoLister) ListSessionRepoClaims(context.Context) ([]volumes.SessionRepoClaim, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]volumes.SessionRepoClaim(nil), f.claims...), f.err
}

// sweepRig is a rig with a lister and remover wired, and one claim per session
// seeded below.
type sweepRig struct {
	*convAPIRig
	lister *fakeRepoLister
	rem    *fakeRepoRemover
}

func newSweepRig(t *testing.T, retention time.Duration) *sweepRig {
	t.Helper()
	rig := newConvAPIRig(t, nil)
	r := &sweepRig{convAPIRig: rig, lister: &fakeRepoLister{}, rem: &fakeRepoRemover{}}
	rig.api.WithRepoWorkspaces(r.rem)
	rig.api.WithReposRetention(retention, r.lister)
	rig.api.reposQ = rig.db
	rig.api.runner.repoQuotaText = rig.api.quotaFullText // what NewSessionAPI wires
	return r
}

// session seeds a session in status that was last used age ago, with a claim
// that is (or is not) mounted; it returns the id.
func (r *sweepRig) session(t *testing.T, status string, age time.Duration, mounted bool) string {
	t.Helper()
	id, cid := r.seededSession(t, 0)
	r.setStatus(cid, status)
	r.db.mu.Lock()
	c := r.db.convs[cid]
	c.UpdatedAt = pgtype.Timestamptz{Time: time.Now().Add(-age), Valid: true}
	r.db.convs[cid] = c
	r.db.mu.Unlock()
	r.lister.mu.Lock()
	r.lister.claims = append(r.lister.claims, volumes.SessionRepoClaim{
		Name: volumes.SessionReposClaim(id), SessionID: id, Created: time.Now().Add(-age), Mounted: mounted,
	})
	r.lister.mu.Unlock()
	return id
}

func (r *sweepRig) released(id string) bool {
	u, _ := parseUUID(id)
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	_, ok := r.db.released[u]
	return ok
}

func (r *sweepRig) removed(id string) bool {
	r.rem.mu.Lock()
	defer r.rem.mu.Unlock()
	for _, x := range r.rem.ids {
		if x == id {
			return true
		}
	}
	return false
}

// An idle session unused past the retention loses its claim and is marked
// released; a young one, and one running, keep it. A claim a pod mounts, and
// one already terminating, are never removed however old the session.
// Kills: ignoring the retention, deleting a mounted claim, a missing mark.
func TestReposSweepReleasesPastRetentionOnly(t *testing.T) {
	t.Parallel()
	r := newSweepRig(t, 24*time.Hour)
	old := r.session(t, SessionIdle, 25*time.Hour, false)
	interrupted := r.session(t, SessionInterrupted, 48*time.Hour, false)
	young := r.session(t, SessionIdle, time.Hour, false)
	running := r.session(t, SessionRunning, 72*time.Hour, false)
	mounted := r.session(t, SessionIdle, 72*time.Hour, true)
	terminating := r.session(t, SessionIdle, 72*time.Hour, false)
	r.lister.claims[len(r.lister.claims)-1].Terminating = true

	res := r.api.sweepRepoWorkspacesOnce(context.Background())
	if res.released != 2 {
		t.Errorf("released %d, want 2", res.released)
	}
	for _, id := range []string{old, interrupted} {
		if !r.removed(id) || !r.released(id) {
			t.Errorf("session %s: removed=%v marked=%v, want both", id, r.removed(id), r.released(id))
		}
	}
	for name, id := range map[string]string{"young": young, "running": running, "mounted": mounted, "terminating": terminating} {
		if r.removed(id) || r.released(id) {
			t.Errorf("%s session's workspace was released (removed=%v marked=%v)", name, r.removed(id), r.released(id))
		}
	}
}

// A stopped or failed session's claim goes after the short grace, not the
// retention; before the grace it stays.
// Kills: holding ended sessions to the full retention, and no grace.
func TestReposSweepReleasesEndedSessionsAfterTheGrace(t *testing.T) {
	t.Parallel()
	r := newSweepRig(t, 24*time.Hour)
	stopped := r.session(t, SessionStopped, 30*time.Minute, false)
	failed := r.session(t, SessionFailed, 30*time.Minute, false)
	fresh := r.session(t, SessionStopped, time.Minute, false)
	r.api.sweepRepoWorkspacesOnce(context.Background())
	for _, id := range []string{stopped, failed} {
		if !r.removed(id) || !r.released(id) {
			t.Errorf("ended session %s: removed=%v marked=%v, want both", id, r.removed(id), r.released(id))
		}
	}
	if r.removed(fresh) {
		t.Error("a session stopped a minute ago lost its workspace inside the grace")
	}
}

// A retention of 0 never deletes anything.
// Kills: treating 0 as "now".
func TestReposSweepDisabledAtZero(t *testing.T) {
	t.Parallel()
	r := newSweepRig(t, 0)
	id := r.session(t, SessionStopped, 1000*time.Hour, false)
	res := r.api.sweepRepoWorkspacesOnce(context.Background())
	if res != (reposSweepResult{}) || r.removed(id) {
		t.Errorf("sweep with retention 0 did something: %+v, removed=%v", res, r.removed(id))
	}
}

// A session with a run here, or a resume in progress, keeps its claim; a claim
// whose session is gone is released once it is older than the retention.
// Kills: skipping the resume mark and the live run check.
func TestReposSweepSkipsLiveSessionsAndReleasesOrphans(t *testing.T) {
	t.Parallel()
	r := newSweepRig(t, 24*time.Hour)
	resuming := r.session(t, SessionIdle, 48*time.Hour, false)
	done, ok := r.api.runner.beginResume(resuming)
	if !ok {
		t.Fatal("no resume mark")
	}
	defer done()
	orphan := "aaaaaaaa-2222-4333-8444-555555555555"
	youngOrphan := "bbbbbbbb-2222-4333-8444-555555555555"
	r.lister.claims = append(r.lister.claims,
		volumes.SessionRepoClaim{Name: volumes.SessionReposClaim(orphan), SessionID: orphan, Created: time.Now().Add(-48 * time.Hour)},
		volumes.SessionRepoClaim{Name: volumes.SessionReposClaim(youngOrphan), SessionID: youngOrphan, Created: time.Now().Add(-time.Hour)})
	r.api.sweepRepoWorkspacesOnce(context.Background())
	if r.removed(resuming) {
		t.Error("a claim of a session being resumed was released")
	}
	if !r.removed(orphan) {
		t.Error("an old claim with no session was kept")
	}
	if r.removed(youngOrphan) {
		t.Error("a young claim with no session was released")
	}
}

// A failing listing or a failing delete releases nothing it did not delete and
// does not mark the session.
// Kills: marking before the delete succeeds.
func TestReposSweepFailureDoesNotMark(t *testing.T) {
	t.Parallel()
	r := newSweepRig(t, time.Hour)
	id := r.session(t, SessionIdle, 5*time.Hour, false)
	r.rem.fail = errors.New("api down")
	res := r.api.sweepRepoWorkspacesOnce(context.Background())
	if res.failed != 1 || res.released != 0 || r.released(id) {
		t.Errorf("result %+v, marked=%v: want one failure and no mark", res, r.released(id))
	}
	r.rem.fail = nil
	r.lister.err = errors.New("list down")
	r.rem.ids = nil
	if res := r.api.sweepRepoWorkspacesOnce(context.Background()); res != (reposSweepResult{}) || len(r.rem.ids) != 0 {
		t.Errorf("a failed listing did something: %+v %v", res, r.rem.ids)
	}
}

// The session read says when its workspace was released, and a launch that
// mounts a claim again clears it.
// Kills: leaving the field off the read, and never clearing the mark.
func TestSessionReadShowsReleasedWorkspaceAndResumeClearsIt(t *testing.T) {
	t.Parallel()
	r := newSweepRig(t, time.Hour)
	c := r.create(t, "hi")
	r.waitTurns(t, c.ID, 1)
	r.endIdle(t, c.ID, 0)
	if got := r.get(t, c.ID).Body.Conversation.ReposReleasedAt; got != nil {
		t.Fatalf("a fresh session reads released at %v", got)
	}
	id, _ := parseUUID(c.ID)
	_ = r.db.MarkSessionReposReleased(context.Background(), id)
	if got := r.get(t, c.ID).Body.Conversation.ReposReleasedAt; got == nil {
		t.Fatal("a released workspace is not on the session read")
	}
	// The driver reports the claim mounted on the next launch.
	if rec := r.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	r.waitTurns(t, c.ID, 2)
	run := r.api.runner.activeSession(c.ID)
	if run == nil {
		t.Fatal("no run after the resume")
	}
	run.repoWorkspaceResult(true, nil)
	if got := r.get(t, c.ID).Body.Conversation.ReposReleasedAt; got != nil {
		t.Errorf("the mark survived a launch that mounted a claim: %v", got)
	}
}

// A launch whose claim the storage quota refused stores a notice that names
// the quota and the retention; another failure stores none.
// Kills: no notice, a generic notice, and a notice for every error.
func TestRepoWorkspaceQuotaNotice(t *testing.T) {
	t.Parallel()
	r := newSweepRig(t, 24*time.Hour)
	c := r.create(t, "hi")
	r.waitTurns(t, c.ID, 1)
	run := r.api.runner.activeSession(c.ID)
	if run == nil {
		t.Fatal("no run")
	}
	gr := schema.GroupResource{Resource: "persistentvolumeclaims"}
	run.repoWorkspaceResult(false, errors.New("create claim: connection refused"))
	run.repoWorkspaceResult(false, apierrors.NewForbidden(gr, "x", errors.New("exceeded quota: harness, requested: requests.storage=10Gi")))
	var notices []string
	cid, _ := parseUUID(c.ID)
	waitUntil(t, "the quota notice is stored", func() bool {
		notices = nil
		r.db.mu.Lock()
		defer r.db.mu.Unlock()
		for _, e := range r.db.events[cid] {
			if e.Kind == noticeEventKind && strings.Contains(string(e.Event), "storage quota") {
				notices = append(notices, string(e.Event))
			}
		}
		return len(notices) > 0
	})
	if len(notices) != 1 {
		t.Fatalf("%d quota notices, want 1: %v", len(notices), notices)
	}
	for _, want := range []string{NoticeRepoWorkspaceQuota, "harness, requests.storage", "24h0m0s", "ask an admin"} {
		if !strings.Contains(notices[0], want) {
			t.Errorf("notice %s lacks %q", notices[0], want)
		}
	}
}
