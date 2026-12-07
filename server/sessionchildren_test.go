package server

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// These tests cover the parent link of a session (IMM-2652, child A of
// IMM-2650): the cascade stop, over the run loop and fake harnesses. The SQL
// (the columns, the cascade on delete, the restart sweep) is tested against
// Postgres in db/conversation_parent_test.go, in CI.

// startChildOf starts a session that parent started, in the same
// project, as a child's launch does, at depth one more than parent's.
func (rig *convRig) startChildOf(parent *sessionRun, depth int16, first string) (*sessionRun, error) {
	id, err := newUUID()
	if err != nil {
		return nil, err
	}
	if first == "child task" {
		inner := rig.launcher.onPrompt
		rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
			if l := s.promptList(); len(l) == 1 && strings.Contains(l[0], "child task") {
				return
			}
			inner(s, promptID)
		}
	}
	p := labPlan{
		cfg:     LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:  []byte(convSecret),
		harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
	}
	row := sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1,
		ParentSessionID: parent.id, Depth: depth}
	return rig.runner.startSession(row, p, first, nil)
}

// mustChildOf is startChildOf, failing the test on an error, once the child
// has said Hello.
func (rig *convRig) mustChildOf(t *testing.T, parent *sessionRun, depth int16) *sessionRun {
	t.Helper()
	c, err := rig.startChildOf(parent, depth, "child task")
	if err != nil {
		t.Fatal(err)
	}
	rig.hello(t, c)
	// A dispatched child is owed to its parent (single-reply) until its first
	// result is handed over (IMM-3101); only such a child is stopped with it.
	c.mu.Lock()
	c.singleReply = true
	c.mu.Unlock()
	return c
}

// hello waits until r's harness has said Hello.
func (rig *convRig) hello(t *testing.T, r *sessionRun) {
	t.Helper()
	waitUntil(t, "the harness said Hello", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.helloed
	})
}

// sessionOf is the fake session launched for session r.
func (rig *convRig) sessionOf(t *testing.T, r *sessionRun) *fakeLabSession {
	t.Helper()
	rig.launcher.mu.Lock()
	defer rig.launcher.mu.Unlock()
	for _, s := range rig.launcher.sessions {
		if s.spec.SessionID == r.idStr {
			return s
		}
	}
	t.Fatalf("no harness launched for %s", r.idStr)
	return nil
}

// storedStatuses are the final statuses written for session r.
func (rig *convRig) storedStatuses(r *sessionRun) []string {
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	var out []string
	for _, s := range rig.store.statuses {
		if s.ID == r.id {
			out = append(out, s.Status)
		}
	}
	return out
}

// lastOf is the final status of a run's writes: a run writes running and idle
// as it goes, and its end last.
func lastOf(statuses []string) string {
	if len(statuses) == 0 {
		return ""
	}
	return statuses[len(statuses)-1]
}

// assertFinished fails at once unless r has finished.
func assertFinished(t *testing.T, what string, r *sessionRun) {
	t.Helper()
	select {
	case <-r.finished:
	default:
		t.Fatalf("%s was still in flight when its parent had finished", what)
	}
}

func finishedWithin(t *testing.T, what string, r *sessionRun) {
	t.Helper()
	select {
	case <-r.finished:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatalf("%s did not finish", what)
	}
}

// TestParentStopStopsChildrenAtOnce: a stop of the parent reaches its live
// children while the parent's own harness is still going down, not after.
// The parent's harness is held in Stop; the child's is stopped, and its row
// written stopped, before the hold is released. Kills: dropping the cascade
// from requestStop leaves the child running until the parent's run ends,
// which the held stop stops from happening (a timeout in the wait below).
func TestParentStopStopsChildrenAtOnce(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	parent := rig.start(t, "parent task")
	rig.hello(t, parent)
	child := rig.mustChildOf(t, parent, 1)
	hold := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	t.Cleanup(release) // so a failed assertion does not leave the run held
	ps := rig.sessionOf(t, parent)
	ps.mu.Lock()
	ps.holdStop = hold
	ps.mu.Unlock()

	if !parent.requestStop() {
		t.Fatal("the parent's stop was refused")
	}
	// Straight after the parent's stop returns, with its harness still held,
	// the child's stop has been requested: an assertion, not a wait.
	child.mu.Lock()
	asked := child.userStopped && child.closing
	child.mu.Unlock()
	if !asked {
		t.Fatal("the parent's stop returned without requesting the child's stop")
	}
	finishedWithin(t, "the child, while its parent's harness is held", child)
	if got := rig.storedStatuses(child); lastOf(got) != SessionStopped {
		t.Errorf("child statuses = %v, want last [stopped]", got)
	}
	if n := rig.sessionOf(t, child).stopCount(); n != 1 {
		t.Errorf("child harness stopped %d times, want 1", n)
	}
	select {
	case <-parent.finished:
		t.Fatal("the parent finished while its harness was held")
	default:
	}
	release()
	finishedWithin(t, "the parent", parent)
	if got := rig.storedStatuses(parent); lastOf(got) != SessionStopped {
		t.Errorf("parent statuses = %v, want last [stopped]", got)
	}
}

// TestParentFinishingStopsChildren: a parent that finishes without a stop
// (its harness ends between turns, as a redirect or a restart of it does)
// still stops its live children, and a grandchild with them (depth 2). The
// child ends stopped, not idle. Kills: dropping stopChildren from run leaves
// both running, the wait below timing out.
func TestParentFinishingStopsChildren(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	parent := rig.start(t, "parent task")
	rig.hello(t, parent)
	child := rig.mustChildOf(t, parent, 1)
	grand := rig.mustChildOf(t, child, 2)

	endBetweenTurns(t, parent)
	finishedWithin(t, "the parent", parent)
	// The parent's run ends only after its children's have: once it has
	// finished, they have, so these are assertions, not waits.
	assertFinished(t, "the child", child)
	assertFinished(t, "the grandchild", grand)
	for name, r := range map[string]*sessionRun{"child": child, "grandchild": grand} {
		if got := rig.storedStatuses(r); lastOf(got) != SessionStopped {
			t.Errorf("%s statuses = %v, want last [stopped]", name, got)
		}
	}
	if got := rig.storedStatuses(parent); lastOf(got) != SessionIdle {
		t.Errorf("parent statuses = %v, want last [idle]: only its children are stopped", got)
	}
}

// TestParentStopStopsGrandchildren: the cascade is through every depth, so a
// stop of the root reaches a depth-2 child whose own parent is also live.
// Kills: stopping only the direct children (the grandchild stays running).
func TestParentStopStopsGrandchildren(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	parent := rig.start(t, "parent task")
	rig.hello(t, parent)
	child := rig.mustChildOf(t, parent, 1)
	grand := rig.mustChildOf(t, child, 2)
	parent.requestStop()
	finishedWithin(t, "the parent", parent)
	assertFinished(t, "the child", child)
	assertFinished(t, "the grandchild", grand)
	if got := rig.storedStatuses(grand); lastOf(got) != SessionStopped {
		t.Errorf("grandchild statuses = %v, want last [stopped]", got)
	}
}

// TestFinishedChildIsLeftAlone: a child that already ended (stopped, its
// harness gone) is not in flight, so its parent's stop neither stops it
// again nor rewrites its status; a live sibling is stopped. Kills: the
// cascade selecting by parent without regard to the run being live would
// have nothing to find here, so the kill is on the sibling pair: stopping
// every row of the parent, not the live ones, writes a second status for
// the finished child.
func TestFinishedChildIsLeftAlone(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	parent := rig.start(t, "parent task")
	rig.hello(t, parent)
	// Not owed: it ends after its turn, stopped, as a resumed child does
	// (IMM-3101).
	done, err := rig.startChildOf(parent, 1, "done task")
	if err != nil {
		t.Fatal(err)
	}
	finishedWithin(t, "the finished child", done)
	live := rig.mustChildOf(t, parent, 1)
	before := rig.sessionOf(t, done).stopCount()
	writes := len(rig.storedStatuses(done))

	parent.requestStop()
	finishedWithin(t, "the live child", live)
	finishedWithin(t, "the parent", parent)
	if got := rig.storedStatuses(done); lastOf(got) != SessionStopped || len(got) != writes {
		t.Errorf("finished child statuses = %v, want its own, ending stopped, and no write since its parent's stop (%d)", got, writes)
	}
	if got := rig.storedStatuses(live); lastOf(got) != SessionStopped {
		t.Errorf("live child statuses = %v, want last [stopped]", got)
	}
	if n := rig.sessionOf(t, done).stopCount(); n != before {
		t.Errorf("finished child's harness stopped %d more times", n-before)
	}
}

// TestChildOfOtherParentIsNotStopped: only the stopped session's own
// children go. Kills: matching children by project instead of by parent.
func TestChildOfOtherParentIsNotStopped(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	a := rig.start(t, "a")
	b := rig.start(t, "b")
	rig.hello(t, a)
	rig.hello(t, b)
	ac := rig.mustChildOf(t, a, 1)
	bc := rig.mustChildOf(t, b, 1)
	a.requestStop()
	finishedWithin(t, "a's child", ac)
	finishedWithin(t, "a", a)
	select {
	case <-bc.finished:
		t.Fatal("b's child was stopped by a's stop")
	case <-b.finished:
		t.Fatal("b was stopped by a's stop")
	default:
	}
	b.requestStop()
	finishedWithin(t, "b's child", bc)
}

// TestChildLaunchNeedsALiveParent: a new child launches only under a parent
// in flight here. A parent that has ended refuses it (errParentEnded), and
// nothing is registered. Kills: dropping the guard in launchSession
// starts a child whose parent is gone.
func TestChildLaunchNeedsALiveParent(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	parent := rig.start(t, "parent task")
	rig.hello(t, parent)
	parent.requestStop()
	finishedWithin(t, "the parent", parent)
	c, err := rig.startChildOf(parent, 1, "late")
	if !errors.Is(err, errParentEnded) {
		t.Fatalf("child of an ended parent: run %v, error %v, want errParentEnded", c, err)
	}
	if n := len(rig.runner.activeChildrenOf(parent.idStr)); n != 0 {
		t.Errorf("%d children registered under an ended parent", n)
	}
	// A parent this server never ran is the same: nothing can stop its child.
	ghost, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.startChildOf(&sessionRun{id: ghost}, 1, "x"); !errors.Is(err, errParentEnded) {
		t.Errorf("child of an unknown parent: error %v, want errParentEnded", err)
	}
}

// TestChildCannotLaunchAfterTheLastSweep: once a parent has stopped its
// children for the last time, a child launched in the window before the
// parent leaves the run table is refused rather than left to outlive it. The
// parent's final status write is held to open the window. Kills: dropping the
// childrenClosed term from the guard registers the child, which then runs
// with no parent left to stop it.
func TestChildCannotLaunchAfterTheLastSweep(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	parent := rig.start(t, "parent task")
	rig.hello(t, parent)
	held, release := make(chan struct{}), make(chan struct{})
	rig.store.mu.Lock()
	rig.store.statusHook = func(a sqlc.SetSessionStatusParams) {
		if a.ID == parent.id && a.Status == SessionStopped {
			close(held)
			<-release
		}
	}
	rig.store.mu.Unlock()
	parent.requestStop()
	select {
	case <-held:
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the parent never reached its final status write")
	}
	if rig.runner.activeSession(parent.idStr) == nil {
		t.Fatal("the parent left the run table before its final write: no window to test")
	}
	if _, err := rig.startChildOf(parent, 1, "late"); !errors.Is(err, errParentEnded) {
		t.Errorf("child launched in the window: error %v, want errParentEnded", err)
	}
	close(release)
	finishedWithin(t, "the parent", parent)
}

// TestRootSessionsAreUnchanged: a session with no parent has no
// parent id, and stopping one with no children behaves as before.
func TestRootSessionsAreUnchanged(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	r := rig.start(t, "task")
	rig.hello(t, r)
	if r.parentID != "" {
		t.Errorf("a root run has parent %q", r.parentID)
	}
	if got := parentIDOf(sqlc.Session{ParentSessionID: pgtype.UUID{}}); got != "" {
		t.Errorf("parentIDOf(root) = %q", got)
	}
	r.requestStop()
	finishedWithin(t, "the run", r)
	if got := rig.storedStatuses(r); lastOf(got) != SessionStopped {
		t.Errorf("statuses = %v, want last [stopped]", got)
	}
}

// ListSessionParentLinks is the query's: the children among ids.
func (m *memConvDB) ListSessionParentLinks(_ context.Context, ids []pgtype.UUID) ([]sqlc.ListSessionParentLinksRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failParentLinks {
		return nil, errStoreDown
	}
	var out []sqlc.ListSessionParentLinksRow
	for _, id := range ids {
		if c, ok := m.convs[id]; ok && c.ParentSessionID.Valid {
			out = append(out, sqlc.ListSessionParentLinksRow{ID: c.ID, ParentSessionID: c.ParentSessionID,
				ParentToolCallID: c.ParentToolCallID, Depth: c.Depth})
		}
	}
	return out, nil
}

// ListSessionChildren is the query's: id's direct children, oldest first.
func (m *memConvDB) ListSessionChildren(_ context.Context, id pgtype.UUID) ([]sqlc.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failParentLinks {
		return nil, errStoreDown
	}
	var out []sqlc.Session
	for _, c := range m.convs {
		if c.ParentSessionID == id {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Time.Equal(out[j].CreatedAt.Time) {
			return out[i].CreatedAt.Time.Before(out[j].CreatedAt.Time)
		}
		return uuidString(out[i].ID) < uuidString(out[j].ID)
	})
	return out, nil
}

// CountSessionChildren is the query's: direct children per parent among ids.
func (m *memConvDB) CountSessionChildren(_ context.Context, ids []pgtype.UUID) ([]sqlc.CountSessionChildrenRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failParentLinks {
		return nil, errStoreDown
	}
	counts := map[pgtype.UUID]int64{}
	for _, c := range m.convs {
		if c.ParentSessionID.Valid {
			counts[c.ParentSessionID]++
		}
	}
	var out []sqlc.CountSessionChildrenRow
	for _, id := range ids {
		if n := counts[id]; n > 0 {
			out = append(out, sqlc.CountSessionChildrenRow{ParentSessionID: id, Children: n})
		}
	}
	return out, nil
}

// storedChild adds a stored session that parent started, last updated at.
func (rig *activityRig) storedChild(t *testing.T, project, parent, status, toolCall string, depth int16, at time.Time) string {
	t.Helper()
	id := rig.stored(t, project, status, "claude-test", at)
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	cid := mustUUID(t, id)
	c := rig.db.convs[cid]
	c.ParentSessionID, c.Depth = mustUUID(t, parent), depth
	if toolCall != "" {
		c.ParentToolCallID = pgtype.Text{String: toolCall, Valid: true}
	}
	rig.db.convs[cid] = c
	return id
}

// TestActivityNestsAChildUnderItsParent: a child is listed straight after its
// parent, a grandchild after the child, though the child is the newest row;
// each carries its parent, tool call and depth, and a root carries none.
// Kills: dropping the regrouping leaves the newest-first order; dropping a
// field leaves it empty.
func TestActivityNestsAChildUnderItsParent(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	parent := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	other := rig.stored(t, rig.project, SessionRunning, "m", activityT0.Add(time.Minute))
	child := rig.storedChild(t, rig.project, parent, SessionRunning, "toolu_1", 1, activityT0.Add(2*time.Minute))
	grand := rig.storedChild(t, rig.project, child, SessionRunning, "toolu_2", 2, activityT0.Add(3*time.Minute))
	got := rig.list(t, "")
	if want := []string{other, parent, child, grand}; !reflect.DeepEqual(sessionIDs(got), want) {
		t.Fatalf("sessions = %v, want %v (a child follows its parent)", sessionIDs(got), want)
	}
	for _, s := range got {
		switch s.ID {
		case parent, other:
			if s.ParentSessionID != nil {
				t.Errorf("root %s carries parent_session_id %v", s.ID, s.ParentSessionID)
			}
			if s.ParentConversationID != nil || s.ParentToolCallID != nil || s.Depth != 0 {
				t.Errorf("root %s carries a link: %v %v %d", s.ID, s.ParentConversationID, s.ParentToolCallID, s.Depth)
			}
		case child:
			// IMM-2662: parent_session_id carries the same value under its session name.
			if s.ParentSessionID == nil || *s.ParentSessionID != parent {
				t.Errorf("child parent_session_id = %v, want %s", s.ParentSessionID, parent)
			}
			if s.ParentConversationID == nil || *s.ParentConversationID != parent || s.ParentToolCallID == nil || *s.ParentToolCallID != "toolu_1" || s.Depth != 1 {
				t.Errorf("child link = %v %v %d, want %s toolu_1 1", s.ParentConversationID, s.ParentToolCallID, s.Depth, parent)
			}
		case grand:
			if s.ParentConversationID == nil || *s.ParentConversationID != child || s.Depth != 2 {
				t.Errorf("grandchild link = %v %d, want %s 2", s.ParentConversationID, s.Depth, child)
			}
		}
	}
}

// TestActivityChildWithoutParentOnThePageKeepsItsPlace: the parent is left out
// by the status filter, so the child stays where its order puts it and still
// names its parent. A child with no recorded tool call has none to show.
func TestActivityChildWithoutParentOnThePageKeepsItsPlace(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	parent := rig.stored(t, rig.project, SessionStopped, "m", activityT0)
	other := rig.stored(t, rig.project, SessionRunning, "m", activityT0.Add(time.Minute))
	child := rig.storedChild(t, rig.project, parent, SessionRunning, "", 1, activityT0.Add(2*time.Minute))
	got := rig.list(t, "")
	if want := []string{child, other}; !reflect.DeepEqual(sessionIDs(got), want) {
		t.Fatalf("sessions = %v, want %v", sessionIDs(got), want)
	}
	if got[0].ParentConversationID == nil || *got[0].ParentConversationID != parent || got[0].ParentToolCallID != nil {
		t.Errorf("child link = %v %v, want parent %s and no tool call", got[0].ParentConversationID, got[0].ParentToolCallID, parent)
	}
}

// TestActivityChildrenOfAnUnreadableProjectAreNotListed: a caller who cannot
// read the project sees neither the parent nor the child, and does not learn
// of them through a link; the readable project's own child still nests.
// Kills: listing children outside the readable filter.
func TestActivityChildrenOfAnUnreadableProjectAreNotListed(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	hiddenParent := rig.stored(t, rig.other, SessionRunning, "m", activityT0)
	rig.storedChild(t, rig.other, hiddenParent, SessionRunning, "toolu_h", 1, activityT0.Add(time.Minute))
	parent := rig.stored(t, rig.project, SessionRunning, "m", activityT0.Add(2*time.Minute))
	child := rig.storedChild(t, rig.project, parent, SessionRunning, "toolu_v", 1, activityT0.Add(3*time.Minute))
	if got := rig.list(t, ""); !reflect.DeepEqual(sessionIDs(got), []string{parent, child}) {
		t.Fatalf("sessions = %v, want only the readable project's %v", sessionIDs(got), []string{parent, child})
	}
	rig.bindAs(t)
	if got := rig.list(t, ""); len(got) != 0 {
		t.Fatalf("a caller with no read sees %v", sessionIDs(got))
	}
	// And the link lookup is not made for a page with no rows.
	rig.db.mu.Lock()
	rig.db.failParentLinks = true
	rig.db.mu.Unlock()
	if got := rig.list(t, ""); len(got) != 0 {
		t.Fatalf("an empty page read the links: %v", sessionIDs(got))
	}
}

// TestActivityParentLinkFailureIs500: the links are read with the page, so a
// store that cannot answer fails the listing rather than listing children as
// roots.
func TestActivityParentLinkFailureIs500(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	rig.db.mu.Lock()
	rig.db.failParentLinks = true
	rig.db.mu.Unlock()
	if rec := rig.do(t, http.MethodGet, ActivityPath, ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET activity with the link read failing = %d, want 500: %s", rec.Code, rec.Body)
	}
}

// TestSweepFailsOrphanedChildren: a restart leaves a running child an orphan,
// since its parent's run died with the server and no one can resume it: it is
// failed, where a running root is interrupted (resumable). A child that is
// idle is untouched, and a resumed child (single_reply cleared) is interrupted
// like a root. Kills: the sweep treating a child as a root, or every child as
// an orphan.
func TestSweepFailsOrphanedChildren(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	root := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	orphan := rig.storedChild(t, rig.project, root, SessionRunning, "toolu_1", 1, activityT0)
	idle := rig.storedChild(t, rig.project, root, SessionIdle, "toolu_2", 1, activityT0)
	// A resumed child (IMM-3101) has had its first result: single_reply is
	// clear and it owes its parent nothing, so it is resumable, not failed.
	resumed := rig.storedChild(t, rig.project, root, SessionRunning, "toolu_3", 1, activityT0)
	rig.db.mu.Lock()
	for id, single := range map[string]bool{orphan: true, resumed: false} {
		c := rig.db.convs[mustUUID(t, id)]
		c.SingleReply = single
		rig.db.convs[mustUUID(t, id)] = c
	}
	rig.db.mu.Unlock()
	if err := rig.api.runner.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{root: SessionInterrupted, orphan: SessionFailed, idle: SessionIdle, resumed: SessionInterrupted} {
		if got := rig.storedRow(id).Status; got != want {
			t.Errorf("%s is %s after the sweep, want %s", id, got, want)
		}
	}
}

// TestDeletingAParentWithALiveChildIsRefused (IMM-3101): DELETE of a parent
// whose child's run is live answers 409 naming the sub-agent, and stops
// nothing: the child's harness stays up and both rows stay. Once the child
// has stopped, the delete answers 204 and the child's rows go with the
// parent's (the foreign key, in the SQL: db/conversation_parent_test.go).
// Kills: a delete that stops the child and then deletes it under a person.
func TestDeletingAParentWithALiveChildIsRefused(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.grantDelete()
	parent := rig.create(t, "parent")
	waitUntil(t, "parent launch", func() bool { return len(rig.launcher.all()) == 1 })
	parentRun := rig.api.runner.activeSession(parent.ID)
	if parentRun == nil {
		t.Fatal("the parent is not in flight")
	}
	childID, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	p := labPlan{
		cfg:     LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:  []byte(convSecret),
		harness: LabHarness{Image: "registry.invalid/harness:1"},
	}
	childRow := sqlc.Session{ID: childID, ProjectID: mustUUID(t, rig.project), Title: "child",
		Status: SessionRunning, Generation: 1, ParentSessionID: parentRun.id, Depth: 1}
	rig.db.mu.Lock()
	rig.db.convs[childID] = childRow
	rig.db.mu.Unlock()
	child, err := rig.api.runner.startSession(childRow, p, "child task", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "child launch", func() bool { return len(rig.launcher.all()) == 2 })
	rec := rig.deleteConv(t, rig.project, parent.ID)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "child") {
		t.Fatalf("delete with a live child = %d %s, want 409 naming the sub-agent", rec.Code, rec.Body)
	}
	select {
	case <-child.finished:
		t.Fatal("the refused delete stopped the child's run")
	default:
	}
	if n := rig.launcher.all()[1].stopCount(); n != 0 {
		t.Errorf("child harness stopped %d times by a refused delete, want 0", n)
	}
	for _, id := range []string{parent.ID, uuidString(childID)} {
		if left := rig.leftOf(id); !strings.HasPrefix(left, "row=1") {
			t.Errorf("%s after the refused delete: %s, want it kept", id, left)
		}
	}
	child.requestStop()
	finishedWithin(t, "the child, once stopped", child)
	rig.setStatus(childID, SessionStopped)
	if rec := rig.deleteConv(t, rig.project, parent.ID); rec.Code != http.StatusNoContent {
		t.Fatalf("delete once the child stopped = %d, want 204: %s", rec.Code, rec.Body)
	}
	for _, id := range []string{parent.ID, uuidString(childID)} {
		if left := rig.leftOf(id); !strings.HasPrefix(left, "row=0") {
			t.Errorf("%s after the delete: %s, want it gone", id, left)
		}
	}
}

// TestParentEndsWhenAChildNeverFinishes: a child whose run never finishes
// does not hold its parent in flight forever. After twice the stop timeout
// the parent ends, logs, and stores a notice naming the child; a child that
// does finish is waited for as before. Kills: an unbounded wait hangs the
// parent (the wait below times out); dropping the notice leaves none stored.
func TestParentEndsWhenAChildNeverFinishes(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	rig.runner.stopTimeout = 10 * time.Millisecond
	parent := rig.start(t, "parent task")
	rig.hello(t, parent)
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(context.Background())
	stuck := &sessionRun{c: rig.runner, id: id, idStr: uuidString(id), parentID: parent.idStr, singleReply: true,
		cancel: cancel, finished: make(chan struct{}), stopReq: make(chan struct{})}
	rig.runner.mu.Lock()
	rig.runner.active[stuck.idStr] = stuck
	rig.runner.mu.Unlock()
	defer func() {
		rig.runner.mu.Lock()
		delete(rig.runner.active, stuck.idStr)
		rig.runner.mu.Unlock()
	}()

	parent.requestStop()
	finishedWithin(t, "the parent, whose child never finishes", parent)
	if cctx.Err() == nil {
		t.Error("the stuck child's context was not cancelled")
	}
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	var found bool
	for _, e := range rig.store.events {
		if e.Kind == noticeEventKind && strings.Contains(string(e.Event), NoticeChildNotStopped) && strings.Contains(string(e.Event), stuck.idStr) {
			found = true
		}
	}
	if !found {
		t.Error("no child_not_stopped notice naming the stuck child was stored on the parent")
	}
}

// TestDeleteCountsAndRemovesSubSessions: deleting a session deletes every
// session below it, to any depth, with its messages and events, and the
// answer's Huddle-Deleted-Sub-Sessions header says how many. A sibling tree
// is kept, and a session with none answers 0. Kills: a count that stops at
// the direct children says 1; a delete that leaves a child's rows is seen in
// the stored maps.
func TestDeleteCountsAndRemovesSubSessions(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.grantDelete()
	link := func(child, parent string, depth int16) {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		c := rig.db.convs[mustUUID(t, child)]
		c.ParentSessionID, c.Depth = mustUUID(t, parent), depth
		rig.db.convs[mustUUID(t, child)] = c
	}
	root := rig.seedStatus(t, SessionIdle)
	child := rig.seedStatus(t, SessionStopped)
	grand := rig.seedStatus(t, SessionStopped)
	keep := rig.seedStatus(t, SessionIdle)
	keepChild := rig.seedStatus(t, SessionStopped)
	link(child, root, 1)
	link(grand, child, 2)
	link(keepChild, keep, 1)
	rig.db.mu.Lock()
	for _, id := range []string{child, grand} {
		rig.db.events[mustUUID(t, id)] = []sqlc.SessionEvent{{SessionID: mustUUID(t, id), Seq: 1, Kind: "message"}}
	}
	rig.db.mu.Unlock()

	rec := rig.deleteConv(t, rig.project, root)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204: %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Huddle-Deleted-Sub-Sessions"); got != "2" {
		t.Errorf("Huddle-Deleted-Sub-Sessions = %q, want 2 (the child and the grandchild)", got)
	}
	rig.db.mu.Lock()
	for name, id := range map[string]string{"root": root, "child": child, "grandchild": grand} {
		cid := mustUUID(t, id)
		if _, ok := rig.db.convs[cid]; ok || len(rig.db.messages[cid]) != 0 || len(rig.db.events[cid]) != 0 {
			t.Errorf("%s still has a row, messages or events after the delete", name)
		}
	}
	for name, id := range map[string]string{"sibling": keep, "sibling's child": keepChild} {
		if _, ok := rig.db.convs[mustUUID(t, id)]; !ok {
			t.Errorf("%s was deleted with another tree", name)
		}
	}
	rig.db.mu.Unlock()
	if rec := rig.deleteConv(t, rig.project, keepChild); rec.Header().Get("Huddle-Deleted-Sub-Sessions") != "0" {
		t.Errorf("a session with none answers %q, want 0", rec.Header().Get("Huddle-Deleted-Sub-Sessions"))
	}
}
