package server

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// These tests cover the child sweep (IMM-3115) over memConvDB. The SQL (the
// triggers that stamp session_ends and the listing by age) is tested against
// Postgres in db/session_ends_test.go, in CI.

// ListExpiredChildSessions mirrors the query: children stopped or failed whose
// end is older than the retention, oldest first, at most row_limit.
func (m *memConvDB) ListExpiredChildSessions(_ context.Context, a sqlc.ListExpiredChildSessionsParams) ([]pgtype.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cutoff := time.Now().Add(-time.Duration(a.RetentionSeconds * float64(time.Second)))
	var ids []pgtype.UUID
	for id, c := range m.convs {
		at, ok := m.ends[id]
		if ok && c.ParentSessionID.Valid && childEnded(c.Status) && at.Before(cutoff) {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return m.ends[ids[i]].Before(m.ends[ids[j]]) })
	if len(ids) > int(a.RowLimit) {
		ids = ids[:a.RowLimit]
	}
	return ids, nil
}

// CountUnendedSessionDescendants mirrors the query: the sessions below id,
// to any depth, that are not stopped or failed.
func (m *memConvDB) CountUnendedSessionDescendants(_ context.Context, id pgtype.UUID) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	below := map[pgtype.UUID]bool{}
	for grew := true; grew; {
		grew = false
		for cid, ch := range m.convs {
			if !below[cid] && ch.ParentSessionID.Valid && (ch.ParentSessionID == id || below[ch.ParentSessionID]) {
				below[cid], grew = true, true
			}
		}
	}
	var n int64
	for cid := range below {
		if !childEnded(m.convs[cid].Status) {
			n++
		}
	}
	return n, nil
}

// ListSessionChildEnds mirrors the query: the ends of id's direct children.
func (m *memConvDB) ListSessionChildEnds(_ context.Context, id pgtype.UUID) ([]sqlc.SessionEnd, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.SessionEnd
	for cid, c := range m.convs {
		if at, ok := m.ends[cid]; ok && c.ParentSessionID == id {
			out = append(out, sqlc.SessionEnd{SessionID: cid, EndedAt: pgtype.Timestamptz{Time: at, Valid: true}})
		}
	}
	return out, nil
}

// seedChild seeds a session in status below parent ("" for a top-level one)
// that ended ago before now (0 for no session_ends row), and returns its id.
func (rig *convAPIRig) seedChild(t *testing.T, parent, status string, ago time.Duration) string {
	t.Helper()
	id := rig.seedStatus(t, status)
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	cid := mustUUID(t, id)
	if parent != "" {
		c := rig.db.convs[cid]
		c.ParentSessionID = mustUUID(t, parent)
		rig.db.convs[cid] = c
	}
	if ago > 0 {
		if rig.db.ends == nil {
			rig.db.ends = map[pgtype.UUID]time.Time{}
		}
		rig.db.ends[cid] = time.Now().Add(-ago)
	}
	return id
}

func (rig *convAPIRig) kept(id string) bool { return strings.HasPrefix(rig.leftOf(id), "row=1") }

// TestChildSweepDeletesOnlyEndedChildrenPastRetention: with an hour's
// retention the sweep deletes the stopped and the failed child that ended two
// hours ago, with their messages, and leaves a child that ended ten minutes
// ago, an idle (waiting), a running, a queued and an interrupted child, a
// stopped child with an idle child of its own, and top-level sessions, however
// long ago they ended. Kills: a sweep by status alone, one that ignores the
// parent, and one whose cascade takes a waiting grandchild.
func TestChildSweepDeletesOnlyEndedChildrenPastRetention(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithChildRetention(time.Hour)
	parent := rig.seedChild(t, "", SessionStopped, 3*time.Hour)
	topFailed := rig.seedChild(t, "", SessionFailed, 3*time.Hour)
	old := 2 * time.Hour
	stoppedOld := rig.seedChild(t, parent, SessionStopped, old)
	failedOld := rig.seedChild(t, parent, SessionFailed, old)
	recent := rig.seedChild(t, parent, SessionStopped, 10*time.Minute)
	idle := rig.seedChild(t, parent, SessionIdle, old)
	running := rig.seedChild(t, parent, SessionRunning, old)
	queued := rig.seedChild(t, parent, SessionQueued, old)
	interrupted := rig.seedChild(t, parent, SessionInterrupted, old)
	holder := rig.seedChild(t, parent, SessionStopped, old)
	waiting := rig.seedChild(t, holder, SessionIdle, 0)

	res := rig.api.sweepEndedChildrenOnce(context.Background())
	if res.deleted != 2 || res.held != 1 {
		t.Errorf("sweep = %+v, want 2 deleted and 1 held", res)
	}
	for _, id := range []string{stoppedOld, failedOld} {
		if left := rig.leftOf(id); left != "row=0 messages=0 events=0 attachments=0" {
			t.Errorf("an ended child past retention after the sweep: %s, want nothing left", left)
		}
	}
	for name, id := range map[string]string{
		"parent": parent, "top-level failed": topFailed, "recent": recent, "idle": idle, "running": running,
		"queued": queued, "interrupted": interrupted, "holder of a waiting child": holder, "waiting grandchild": waiting,
	} {
		if !rig.kept(id) {
			t.Errorf("%s child was deleted, want it kept", name)
		}
	}
	if !strings.Contains(rig.logs.String(), "ended sub-agent sessions deleted") {
		t.Error("the sweep logged no counts")
	}
	// The waiting grandchild ends: its holder goes with the next pass, and it
	// with it.
	rig.setStatus(mustUUID(t, waiting), SessionStopped)
	res = rig.api.sweepEndedChildrenOnce(context.Background())
	if res.deleted != 1 || res.subSessions != 1 || rig.kept(holder) || rig.kept(waiting) {
		t.Errorf("second sweep = %+v, holder kept %v, grandchild kept %v; want the holder deleted with its child", res, rig.kept(holder), rig.kept(waiting))
	}
}

// TestChildSweepZeroRetentionDisables: a retention of 0 (and an API that was
// never given one) deletes nothing, however long ago a child ended.
func TestChildSweepZeroRetentionDisables(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	parent := rig.seedChild(t, "", SessionStopped, 0)
	child := rig.seedChild(t, parent, SessionStopped, 48*time.Hour)
	if res := rig.api.sweepEndedChildrenOnce(context.Background()); res != (childSweepResult{}) || !rig.kept(child) {
		t.Errorf("sweep with no retention = %+v, child kept %v; want nothing done", res, rig.kept(child))
	}
	rig.api.WithChildRetention(0)
	if res := rig.api.sweepEndedChildrenOnce(context.Background()); res != (childSweepResult{}) || !rig.kept(child) {
		t.Errorf("sweep with retention 0 = %+v, child kept %v; want nothing done", res, rig.kept(child))
	}
	if rig.api.WithChildRetention(-time.Minute).childRetention != 0 {
		t.Error("a negative retention was kept, want 0")
	}
}

// TestChildSweepLeavesAHarnessStillUp: an ended child whose harness is still
// up (on another server, or shutting down) is left for a later pass, as a
// person's delete refuses it, and the others in the batch are still deleted.
func TestChildSweepLeavesAHarnessStillUp(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithChildRetention(time.Hour)
	parent := rig.seedChild(t, "", SessionRunning, 0)
	up := rig.seedChild(t, parent, SessionStopped, 2*time.Hour)
	gone := rig.seedChild(t, parent, SessionFailed, 2*time.Hour)
	rig.launcher.mu.Lock()
	rig.launcher.sessionLive = map[string][]string{up: {"harness-elsewhere"}}
	rig.launcher.mu.Unlock()
	res := rig.api.sweepEndedChildrenOnce(context.Background())
	if res.deleted != 1 || res.skipped != 1 || !rig.kept(up) || rig.kept(gone) {
		t.Errorf("sweep = %+v, harness child kept %v, other kept %v; want the other deleted and the one with a harness kept", res, rig.kept(up), rig.kept(gone))
	}
	if !rig.kept(parent) {
		t.Error("the running parent was deleted")
	}
}

// TestDispatchedChildrenCarryEndedAt: the session read's dispatched_children
// say when an ended child ended, for the switcher's order, and nothing for one
// that has not ended.
func TestDispatchedChildrenCarryEndedAt(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	parent := rig.seedChild(t, "", SessionStopped, 0)
	ended := rig.seedChild(t, parent, SessionStopped, 5*time.Minute)
	live := rig.seedChild(t, parent, SessionRunning, 0)
	pid := mustUUID(t, parent)
	kids, err := rig.db.ListSessionChildren(context.Background(), pid)
	if err != nil {
		t.Fatal(err)
	}
	ends, err := rig.db.ListSessionChildEnds(context.Background(), pid)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*time.Time{}
	for _, c := range rig.api.dispatchedChildren(kids, ends) {
		got[c.ID] = c.EndedAt
	}
	if got[ended] == nil || time.Since(*got[ended]) < 4*time.Minute {
		t.Errorf("ended child's ended_at = %v, want about five minutes ago", got[ended])
	}
	if got[live] != nil {
		t.Errorf("running child's ended_at = %v, want none", got[live])
	}
}
