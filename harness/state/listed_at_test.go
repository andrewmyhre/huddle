package state

import (
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// TestPermissionListedAtIsTheHubsClock (IMM-2012): a held request's ListedAt
// is the hub's time when it was first listed, not the harness's event time,
// and a resync snapshot keeps it, so a timeout counted from it is neither
// moved by a harness's clock nor reset by a reconnect. A request the tree
// first sees in a snapshot is listed at the snapshot's time.
func TestPermissionListedAtIsTheHubsClock(t *testing.T) {
	tr, c := newTree(t)
	c.advance(time.Hour) // the hub's clock, well away from the events' at
	listed := c.now()
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, awaiting), permRequest("a", 3, "req-1", "call-1", "Bash", `{"command":"ls"}`))
	p := tr.View(c.now()).Agent("a").PermissionRequests[0]
	if !p.ListedAt.Equal(listed) || !p.RequestedAt.Equal(at(3).AsTime()) {
		t.Fatalf("listed_at %v requested_at %v, want the hub's %v and the event's %v", p.ListedAt, p.RequestedAt, listed, at(3).AsTime())
	}

	c.advance(5 * time.Second)
	snapAt := c.now()
	err := tr.ApplySnapshot(&harnessv1.Snapshot{Agents: []*harnessv1.AgentNode{{AgentId: "a", State: awaiting, LastSeq: 3,
		PendingPermissions: []*harnessv1.PermissionRequested{
			wirePermission("req-1", "call-1", "Bash", `{"command":"ls"}`),
			wirePermission("req-2", "call-2", "Bash", `{"command":"pwd"}`),
		}}}}, snapAt)
	if err != nil {
		t.Fatal(err)
	}
	ps := tr.View(c.now()).Agent("a").PermissionRequests
	if len(ps) != 2 {
		t.Fatalf("requests after the snapshot = %+v, want two", ps)
	}
	if !ps[0].ListedAt.Equal(listed) {
		t.Errorf("req-1 listed_at after the snapshot = %v, want it kept at %v", ps[0].ListedAt, listed)
	}
	if !ps[1].ListedAt.Equal(snapAt) {
		t.Errorf("req-2 listed_at = %v, want the snapshot's %v", ps[1].ListedAt, snapAt)
	}
}

// TestQuestionListedAtIsTheHubsClock (IMM-2177): a held question's ListedAt
// follows the same rules as a permission request's: the hub's time when it
// was first listed, kept by a resync snapshot, and the snapshot's time for a
// question the tree first sees in one.
func TestQuestionListedAtIsTheHubsClock(t *testing.T) {
	tr, c := newTree(t)
	c.advance(time.Hour)
	listed := c.now()
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, awaiting), toolStart("a", 3, "call-q"), asked("a", 4, "q-1", "call-q"))
	q := tr.View(c.now()).Agent("a").QuestionRequests[0]
	if !q.ListedAt.Equal(listed) || !q.RequestedAt.Equal(at(4).AsTime()) {
		t.Fatalf("listed_at %v requested_at %v, want the hub's %v and the event's %v", q.ListedAt, q.RequestedAt, listed, at(4).AsTime())
	}

	c.advance(5 * time.Second)
	snapAt := c.now()
	err := tr.ApplySnapshot(&harnessv1.Snapshot{Agents: []*harnessv1.AgentNode{{AgentId: "a", State: awaiting, LastSeq: 4,
		PendingQuestions: []*harnessv1.QuestionAsked{wireQuestion("q-1", "call-q"), wireQuestion("q-2", "call-q2")}}}}, snapAt)
	if err != nil {
		t.Fatal(err)
	}
	qs := tr.View(c.now()).Agent("a").QuestionRequests
	if len(qs) != 2 {
		t.Fatalf("questions after the snapshot = %+v, want two", qs)
	}
	if !qs[0].ListedAt.Equal(listed) {
		t.Errorf("q-1 listed_at after the snapshot = %v, want it kept at %v", qs[0].ListedAt, listed)
	}
	if !qs[1].ListedAt.Equal(snapAt) {
		t.Errorf("q-2 listed_at = %v, want the snapshot's %v", qs[1].ListedAt, snapAt)
	}
}
