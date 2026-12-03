package server

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/state"
)

// These tests cover how a dispatched child (IMM-2899) is shown by the session
// read and list: it names its parent and the parent's tool call, the parent's
// summary.sub_agents counts it, and top_level leaves it out of a list.

// withSummary gives the stored session id a summary with subAgents of its own.
func (rig *activityRig) withSummary(t *testing.T, id string, subAgents int) {
	t.Helper()
	enc, err := json.Marshal(LabRunSummary{SubAgents: subAgents})
	if err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	c := rig.db.convs[mustUUID(t, id)]
	c.Summary = enc
	rig.db.convs[mustUUID(t, id)] = c
}

func (rig *activityRig) readSession(t *testing.T, id string) Conversation {
	t.Helper()
	rec := rig.do(t, http.MethodGet, convPath(ConversationPath, rig.project, id), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET session %s = %d: %s", id, rec.Code, rec.Body)
	}
	var out ConversationOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Conversation
}

func (rig *activityRig) listSessions(t *testing.T, query string) []Conversation {
	t.Helper()
	rec := rig.do(t, http.MethodGet, convPath(ConversationsPath, rig.project, "")+query, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET sessions%s = %d: %s", query, rec.Code, rec.Body)
	}
	var out ListConversationsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Sessions
}

func byID(cs []Conversation) map[string]Conversation {
	m := map[string]Conversation{}
	for _, c := range cs {
		m[c.ID] = c
	}
	return m
}

// TestSessionReadAndListNameTheParentOfAChild: the read and the list give a
// child its parent and the parent's tool call, and a root neither.
// Kills: not copying either field in sessionFromRow leaves it nil.
func TestSessionReadAndListNameTheParentOfAChild(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	parent := rig.stored(t, rig.project, SessionIdle, "m", activityT0)
	child := rig.storedChild(t, rig.project, parent, SessionRunning, "toolu_9", 1, activityT0.Add(time.Minute))
	bare := rig.storedChild(t, rig.project, parent, SessionRunning, "", 1, activityT0.Add(2*time.Minute))

	got := rig.readSession(t, child)
	if got.ParentSessionID == nil || *got.ParentSessionID != parent || got.ParentToolCallID == nil || *got.ParentToolCallID != "toolu_9" {
		t.Fatalf("read child link = %v %v, want %s toolu_9", got.ParentSessionID, got.ParentToolCallID, parent)
	}
	if r := rig.readSession(t, parent); r.ParentSessionID != nil || r.ParentToolCallID != nil {
		t.Errorf("read root carries a link: %v %v", r.ParentSessionID, r.ParentToolCallID)
	}
	if b := rig.readSession(t, bare); b.ParentSessionID == nil || b.ParentToolCallID != nil {
		t.Errorf("child with no tool call = %v %v, want a parent and no tool call", b.ParentSessionID, b.ParentToolCallID)
	}
	all := byID(rig.listSessions(t, ""))
	if len(all) != 3 {
		t.Fatalf("list = %d sessions, want 3 (children are listed unless top_level)", len(all))
	}
	if c := all[child]; c.ParentSessionID == nil || *c.ParentSessionID != parent || c.ParentToolCallID == nil || *c.ParentToolCallID != "toolu_9" {
		t.Errorf("listed child link = %v %v", c.ParentSessionID, c.ParentToolCallID)
	}
	if p := all[parent]; p.ParentSessionID != nil {
		t.Errorf("listed root carries parent %v", *p.ParentSessionID)
	}
}

// TestSessionListTopLevelLeavesOutChildren: top_level drops every dispatched
// child, at any depth, and keeps the roots.
// Kills: ignoring TopLevel, or dropping it from the query params, lists the
// children.
func TestSessionListTopLevelLeavesOutChildren(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	parent := rig.stored(t, rig.project, SessionIdle, "m", activityT0)
	other := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(time.Minute))
	child := rig.storedChild(t, rig.project, parent, SessionRunning, "t1", 1, activityT0.Add(2*time.Minute))
	rig.storedChild(t, rig.project, child, SessionRunning, "t2", 2, activityT0.Add(3*time.Minute))

	var ids []string
	for _, c := range rig.listSessions(t, "?top_level=true") {
		ids = append(ids, c.ID)
	}
	if want := []string{other, parent}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("top_level list = %v, want %v", ids, want)
	}
	if n := len(rig.listSessions(t, "?top_level=false")); n != 4 {
		t.Errorf("top_level=false lists %d, want 4", n)
	}
}

// TestParentSummaryCountsDispatchedChildren: summary.sub_agents is the parent's
// own in-process sub-agents plus its direct dispatched children, on the read
// and on the list; a grandchild counts for the child, not the parent.
// Kills: not adding the count leaves the stored 1; counting every descendant
// gives 3 for the parent; adding to a session with no summary would panic.
func TestParentSummaryCountsDispatchedChildren(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	parent := rig.stored(t, rig.project, SessionIdle, "m", activityT0)
	lone := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(time.Minute))
	rig.withSummary(t, parent, 1)
	rig.withSummary(t, lone, 4)
	c1 := rig.storedChild(t, rig.project, parent, SessionRunning, "t1", 1, activityT0.Add(2*time.Minute))
	rig.storedChild(t, rig.project, parent, SessionRunning, "t2", 1, activityT0.Add(3*time.Minute))
	rig.storedChild(t, rig.project, c1, SessionRunning, "t3", 2, activityT0.Add(4*time.Minute))

	if got := rig.readSession(t, parent).Summary; got == nil || got.SubAgents != 3 {
		t.Errorf("read parent sub_agents = %+v, want 1 own + 2 dispatched = 3", got)
	}
	all := byID(rig.listSessions(t, ""))
	if got := all[parent].Summary; got == nil || got.SubAgents != 3 {
		t.Errorf("listed parent sub_agents = %+v, want 3", got)
	}
	if got := all[lone].Summary; got == nil || got.SubAgents != 4 {
		t.Errorf("a session with no children = %+v, want its own 4", got)
	}
	if c := all[c1]; c.Summary != nil {
		t.Errorf("a child with no summary got one: %+v", c.Summary)
	}
}

// TestSessionListFailsWhenChildCountFails: a store error on the count is a
// 500, not a silently low count.
func TestSessionListFailsWhenChildCountFails(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	p := rig.stored(t, rig.project, SessionIdle, "m", activityT0)
	rig.withSummary(t, p, 0)
	rig.db.mu.Lock()
	rig.db.failParentLinks = true
	rig.db.mu.Unlock()
	rec := rig.do(t, http.MethodGet, convPath(ConversationsPath, rig.project, ""), "")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("list with a failing count = %d, want 500", rec.Code)
	}
	rec = rig.do(t, http.MethodGet, convPath(ConversationPath, rig.project, p), "")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("read with a failing count = %d, want 500", rec.Code)
	}
}

// TestGraftDispatchedShowsChildrenAsSubAgents: each direct child becomes a
// sub-agent of the root, with its session id as id and session_id, the
// dispatch call it came from, and a state read from its stored status; a
// grandchild is not the root's.
// Kills: dropping the append leaves no children; dropping SessionID, ParentToolCallID
// or the state mapping fails its own assertion; listing every descendant adds the grandchild.
func TestGraftDispatchedShowsChildrenAsSubAgents(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	parent := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	run := rig.storedChild(t, rig.project, parent, SessionRunning, "toolu_a", 1, activityT0.Add(time.Minute))
	done := rig.storedChild(t, rig.project, parent, SessionStopped, "toolu_b", 1, activityT0.Add(2*time.Minute))
	bad := rig.storedChild(t, rig.project, parent, SessionFailed, "", 1, activityT0.Add(3*time.Minute))
	rig.storedChild(t, rig.project, run, SessionRunning, "toolu_c", 2, activityT0.Add(4*time.Minute))

	view := &LabView{Roots: []LabAgent{{ID: "root", Children: []LabAgent{{ID: "in-process"}}}}}
	rig.api.graftDispatched(rig.kidsOf(t, parent), view)
	kids := view.Roots[0].Children
	if len(kids) != 4 || kids[0].ID != "in-process" {
		t.Fatalf("children = %d, want the in-process one and 3 dispatched", len(kids))
	}
	want := []struct {
		id, call, state string
		terminal        bool
	}{
		{run, "toolu_a", "WORKING", false}, {done, "toolu_b", "STOPPED", true}, {bad, "", "FAILED", true},
	}
	for i, w := range want {
		k := kids[i+1]
		if k.ID != w.id || k.SessionID != w.id || k.ParentID != "root" || k.ParentToolCallID != w.call || k.State != w.state || k.Terminal != w.terminal {
			t.Errorf("child %d = %+v, want id %s call %q state %s terminal %v", i, k, w.id, w.call, w.state, w.terminal)
		}
		if k.Name != "T "+map[string]string{"WORKING": "running", "STOPPED": "stopped", "FAILED": "failed"}[w.state] {
			t.Errorf("child %d name = %q", i, k.Name)
		}
	}
}

// kidsOf is the rows ListSessionChildren gives for parent.
func (rig *activityRig) kidsOf(t *testing.T, parent string) []sqlc.Session {
	t.Helper()
	kids, err := rig.api.q.ListSessionChildren(context.Background(), mustUUID(t, parent))
	if err != nil {
		t.Fatal(err)
	}
	return kids
}

// TestGraftDispatchedLeavesAViewWithNoRootAlone: a view with no root agent yet
// (or none at all) gets no children.
// Kills: dropping the root check indexes an empty Roots and panics.
func TestGraftDispatchedLeavesAViewWithNoRootAlone(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	parent := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	rig.storedChild(t, rig.project, parent, SessionRunning, "t", 1, activityT0.Add(time.Minute))
	kids := rig.kidsOf(t, parent)
	rig.api.graftDispatched(kids, &LabView{})
	rig.api.graftDispatched(kids, nil)
}

// TestEndedParentListsItsDispatchedChildren: a parent no run holds has no view,
// yet its read lists each child with its id, title, status and the dispatch
// call, oldest first, and a session with none has no list; the list omits it.
// Kills: filling the field only when a run is live leaves it empty; dropping the
// tool call, status or name copy fails its own field; an error from the read is a 500.
func TestEndedParentListsItsDispatchedChildren(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	parent := rig.stored(t, rig.project, SessionStopped, "m", activityT0)
	lone := rig.stored(t, rig.project, SessionStopped, "m", activityT0.Add(time.Minute))
	a := rig.storedChild(t, rig.project, parent, SessionStopped, "toolu_a", 1, activityT0.Add(2*time.Minute))
	b := rig.storedChild(t, rig.project, parent, SessionFailed, "", 1, activityT0.Add(3*time.Minute))
	rig.storedChild(t, rig.project, a, SessionStopped, "toolu_g", 2, activityT0.Add(4*time.Minute))
	rig.db.mu.Lock()
	for id, at := range map[string]time.Time{a: activityT0, b: activityT0.Add(time.Hour)} {
		c := rig.db.convs[mustUUID(t, id)]
		c.CreatedAt = pgtype.Timestamptz{Time: at, Valid: true}
		rig.db.convs[mustUUID(t, id)] = c
	}
	rig.db.mu.Unlock()

	got := rig.readSession(t, parent)
	if got.DispatchedChildren == nil || len(got.DispatchedChildren) != 2 {
		t.Fatalf("dispatched_children = %+v, want the 2 direct children", got.DispatchedChildren)
	}
	if c := got.DispatchedChildren[0]; c.ID != a || c.Name != "T stopped" || c.Status != SessionStopped || c.ParentToolCallID != "toolu_a" {
		t.Errorf("first child = %+v", c)
	}
	if c := got.DispatchedChildren[1]; c.ID != b || c.Status != SessionFailed || c.ParentToolCallID != "" {
		t.Errorf("second child = %+v, want failed with no tool call", c)
	}
	if n := len(rig.readSession(t, lone).DispatchedChildren); n != 0 {
		t.Errorf("a session with none lists %d", n)
	}
	for _, c := range rig.listSessions(t, "") {
		if len(c.DispatchedChildren) != 0 {
			t.Errorf("the list carries dispatched_children on %s", c.ID)
		}
	}
	rig.db.mu.Lock()
	rig.db.failParentLinks = true
	rig.db.mu.Unlock()
	if rec := rig.do(t, http.MethodGet, convPath(ConversationPath, rig.project, parent), ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("read with a failing child list = %d, want 500", rec.Code)
	}
}

// TestLiveParentGraftsItsChildrenIntoTheView: the session read of a parent in
// flight holds each dispatched child under its root agent, with the child's
// stored status; the end-to-end wire of graftDispatched into the read.
// Kills: dropping the graft call in detailMessages leaves the root with no
// children.
func TestLiveParentGraftsItsChildrenIntoTheView(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	conv := rig.create(t, "go")
	s := rig.liveSession(t)
	s.mu.Lock()
	s.view = state.View{Roots: []*state.Node{{ID: "main", Name: "main", State: harnessv1.AgentState_IDLE}}}
	s.mu.Unlock()
	kid := rig.storedChild(t, rig.project, conv.ID, SessionRunning, "toolu_z", 1, activityT0)
	waitUntil(t, "the root agent in the view", func() bool {
		v := rig.get(t, conv.ID).Body.View
		return v != nil && len(v.Roots) == 1 && len(v.Roots[0].Children) == 1
	})
	v := rig.get(t, conv.ID).Body.View
	if k := v.Roots[0].Children[0]; k.ID != kid || k.SessionID != kid || k.ParentToolCallID != "toolu_z" || k.State != "WORKING" {
		t.Errorf("grafted child = %+v", k)
	}
}

// TestActivityRowsDoNotListDispatchedChildrenAsSubAgents: the Activity listing
// nests a child row after its parent but never adds it to the parent's
// sub_agents (those are the live view's own), so the UI's fold of a child into
// its parent's row cannot count it twice.
// Kills: a change that puts dispatched children into the row's sub_agents.
func TestActivityRowsDoNotListDispatchedChildrenAsSubAgents(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	parent := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	kid := rig.storedChild(t, rig.project, parent, SessionRunning, "t1", 1, activityT0.Add(time.Minute))
	rows := rig.list(t, "")
	if len(rows) != 2 || rows[0].ID != parent || rows[1].ID != kid {
		t.Fatalf("rows = %v, want the parent then its child", sessionIDs(rows))
	}
	if n := len(rows[0].SubAgents); n != 0 {
		t.Errorf("parent row sub_agents = %d, want 0", n)
	}
}
