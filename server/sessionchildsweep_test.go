package server

import (
	"bytes"
	"context"
	"fmt"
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
// end is older than the retention and whose result was not left undelivered,
// after the page key, oldest first (then by id), at most row_limit.
func (m *memConvDB) ListExpiredChildSessions(_ context.Context, a sqlc.ListExpiredChildSessionsParams) ([]sqlc.ListExpiredChildSessionsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cutoff := time.Now().Add(-time.Duration(a.RetentionSeconds * float64(time.Second)))
	less := func(at time.Time, id pgtype.UUID, bt time.Time, bid pgtype.UUID) bool {
		if !at.Equal(bt) {
			return at.Before(bt)
		}
		return bytes.Compare(id.Bytes[:], bid.Bytes[:]) < 0
	}
	afterSet := a.AfterEndedAt.InfinityModifier != pgtype.NegativeInfinity
	var rows []sqlc.ListExpiredChildSessionsRow
	for id, c := range m.convs {
		at, ok := m.ends[id]
		if !ok || !c.ParentSessionID.Valid || !childEnded(c.Status) || !at.Before(cutoff) || m.undelivered[id] {
			continue
		}
		if afterSet && !less(a.AfterEndedAt.Time, a.AfterID, at, id) {
			continue
		}
		rows = append(rows, sqlc.ListExpiredChildSessionsRow{ID: id, EndedAt: pgtype.Timestamptz{Time: at, Valid: true}})
	}
	sort.Slice(rows, func(i, j int) bool {
		return less(rows[i].EndedAt.Time, rows[i].ID, rows[j].EndedAt.Time, rows[j].ID)
	})
	if len(rows) > int(a.RowLimit) {
		rows = rows[:a.RowLimit]
	}
	return rows, nil
}

// MarkSessionResultUndelivered mirrors the query: it records id, if it exists.
func (m *memConvDB) MarkSessionResultUndelivered(_ context.Context, id pgtype.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.convs[id]; !ok {
		return nil
	}
	if m.undelivered == nil {
		m.undelivered = map[pgtype.UUID]bool{}
	}
	m.undelivered[id] = true
	return nil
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

// TestChildSweepPagesPastHeldChildren: when the oldest full batch of expired
// children are all held (each has an idle child of its own), the pass pages on
// past them and still deletes a later expired child, and the sessions below
// deleted children are counted across batches. Kills: a sweep that lists the
// same oldest batch again and stops when it made no progress, and one that
// overwrites the sub-session count per batch.
func TestChildSweepPagesPastHeldChildren(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithChildRetention(time.Hour)
	parent := rig.seedChild(t, "", SessionRunning, 0)
	var held []string
	for i := range childSweepBatch {
		h := rig.seedChild(t, parent, SessionStopped, 10*time.Hour-time.Duration(i)*time.Minute)
		rig.seedChild(t, h, SessionIdle, 0)
		held = append(held, h)
	}
	// Two later expired children, one in a second batch with a stopped child
	// of its own, and one past it in a third, with one more below.
	later := rig.seedChild(t, parent, SessionStopped, 3*time.Hour)
	rig.seedChild(t, later, SessionStopped, 3*time.Hour)
	fill := []string{later}
	for i := range childSweepBatch - 1 {
		fill = append(fill, rig.seedChild(t, parent, SessionStopped, 3*time.Hour-time.Duration(i+1)*time.Second))
	}
	last := rig.seedChild(t, parent, SessionFailed, 2*time.Hour)
	rig.seedChild(t, last, SessionFailed, 2*time.Hour)

	res := rig.api.sweepEndedChildrenOnce(context.Background())
	if res.held != childSweepBatch {
		t.Errorf("held = %d, want %d", res.held, childSweepBatch)
	}
	// The grandchildren of later and last also have ends past retention and
	// may be deleted directly or with their parent; either way all of the
	// second and third batches' children go.
	for i, id := range append(fill, last) {
		if rig.kept(id) {
			t.Errorf("expired child %d behind the held batch was kept, want deleted", i)
		}
	}
	for _, id := range held {
		if !rig.kept(id) {
			t.Fatal("a held child was deleted")
		}
	}
	if res.deleted+res.subSessions != len(fill)+3 {
		t.Errorf("sweep = %+v, want %d sessions gone in all (deleted plus those below)", res, len(fill)+3)
	}
}

// TestChildSweepCountsSubSessionsAcrossBatches: two batches each delete a
// child with one stopped child of its own (not itself expired, so it goes only
// by the cascade); the pass reports both. Kills: a count overwritten per batch.
func TestChildSweepCountsSubSessionsAcrossBatches(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithChildRetention(time.Hour)
	parent := rig.seedChild(t, "", SessionRunning, 0)
	first := rig.seedChild(t, parent, SessionStopped, 5*time.Hour)
	rig.seedChild(t, first, SessionStopped, 10*time.Minute)
	for i := range childSweepBatch - 1 {
		rig.seedChild(t, parent, SessionStopped, 4*time.Hour+time.Duration(i)*time.Second)
	}
	second := rig.seedChild(t, parent, SessionStopped, 2*time.Hour)
	rig.seedChild(t, second, SessionStopped, 10*time.Minute)
	res := rig.api.sweepEndedChildrenOnce(context.Background())
	if res.deleted != childSweepBatch+1 || res.subSessions != 2 {
		t.Errorf("sweep = %+v, want %d deleted and 2 sub-sessions", res, childSweepBatch+1)
	}
}

// TestChildSweepKeepsAnUndeliveredResult: a child whose result was not
// delivered to its parent is never swept, however long ago it ended, since its
// session is the only copy of the reply; the delivery path records it.
func TestChildSweepKeepsAnUndeliveredResult(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithChildRetention(time.Hour)
	parent := rig.seedChild(t, "", SessionRunning, 0)
	lost := rig.seedChild(t, parent, SessionStopped, 5*time.Hour)
	other := rig.seedChild(t, parent, SessionStopped, 5*time.Hour)
	rig.api.runner.subagentUndelivered = rig.api.markResultUndelivered
	rig.api.runner.deliverSubagent = func(context.Context, string, string, string) error { return fmt.Errorf("parent busy") }
	rig.api.runner.subagentDeliveryDelay = time.Millisecond
	run := &sessionRun{idStr: parent, ctx: context.Background(), log: rig.api.log}
	rig.api.runner.deliverSubagentResult(run, lost, "[Sub-agent finished] x")
	res := rig.api.sweepEndedChildrenOnce(context.Background())
	if res.deleted != 1 || !rig.kept(lost) || rig.kept(other) {
		t.Errorf("sweep = %+v, undelivered kept %v, other kept %v; want only the other deleted", res, rig.kept(lost), rig.kept(other))
	}
}

// TestDispatchedChildEndedAtFollowsLiveStatus: a child whose stored status is
// stopped, with a session_ends stamp, but which runs here again shows running
// and no ended_at. Kills: ended_at taken from the stored status.
func TestDispatchedChildEndedAtFollowsLiveStatus(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	parent := rig.seedChild(t, "", SessionRunning, 0)
	child := rig.seedChild(t, parent, SessionStopped, 5*time.Minute)
	rig.api.runner.mu.Lock()
	if rig.api.runner.active == nil {
		rig.api.runner.active = map[string]*sessionRun{}
	}
	rig.api.runner.active[child] = &sessionRun{c: rig.api.runner, id: mustUUID(t, child), inFlight: true}
	rig.api.runner.mu.Unlock()
	pid := mustUUID(t, parent)
	kids, err := rig.db.ListSessionChildren(context.Background(), pid)
	if err != nil {
		t.Fatal(err)
	}
	ends, err := rig.db.ListSessionChildEnds(context.Background(), pid)
	if err != nil {
		t.Fatal(err)
	}
	got := rig.api.dispatchedChildren(kids, ends)
	if len(got) != 1 || got[0].Status != SessionRunning || got[0].EndedAt != nil {
		t.Errorf("dispatched child = %+v, want running with no ended_at", got)
	}
}
