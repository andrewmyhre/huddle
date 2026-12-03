// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package state

import (
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests pin Node.StateSince and View.LostSince (IMM-2153): when the
// shown state began, on the hub's clock, which the admin Activity listing
// shows as each agent's time in its state.

func wantSince(t *testing.T, v View, id string, want time.Time) {
	t.Helper()
	n := v.Agent(id)
	if n == nil {
		t.Fatalf("agent %q not in view", id)
	}
	if !n.StateSince.Equal(want) {
		t.Fatalf("agent %q StateSince = %v, want %v", id, n.StateSince, want)
	}
}

// A StateChanged to a new state moves StateSince to the hub's time; a
// repeat of the same state does not; any other event leaves it.
func TestStateSinceMovesOnlyOnAChange(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""))
	wantSince(t, tr.View(c.now()), "a", t0)

	c.advance(5 * time.Second)
	mustApply(t, tr, c, set("a", 2, working))
	wantSince(t, tr.View(c.now()), "a", t0.Add(5*time.Second))

	c.advance(5 * time.Second)
	mustApply(t, tr, c, set("a", 3, working), toolStart("a", 4, "t1"), message("a", 5, "hi"))
	wantSince(t, tr.View(c.now()), "a", t0.Add(5*time.Second))

	c.advance(time.Second)
	mustApply(t, tr, c, set("a", 6, idle))
	wantSince(t, tr.View(c.now()), "a", t0.Add(11*time.Second))
}

// The hub's clock counts, not the harness's event time.
func TestStateSinceIsTheHubClock(t *testing.T) {
	tr, c := newTree(t)
	c.advance(time.Hour)
	mustApply(t, tr, c, start("a", 1, "", ""))
	wantSince(t, tr.View(c.now()), "a", t0.Add(time.Hour))
}

// AgentFinished and a compaction start each count as a state change.
func TestStateSinceFinishAndCompaction(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, idle), start("b", 1, "", ""))
	c.advance(3 * time.Second)
	compact := base("a", 3)
	compact.Kind = &harnessv1.AgentEvent_Compaction{Compaction: &harnessv1.Compaction{Phase: harnessv1.CompactionPhase_COMPACTION_PHASE_STARTED}}
	mustApply(t, tr, c, compact, finish("b", 2, stopped, ""))
	v := tr.View(c.now())
	wantState(t, v, "a", working)
	wantSince(t, v, "a", t0.Add(3*time.Second))
	wantState(t, v, "b", stopped)
	wantSince(t, v, "b", t0.Add(3*time.Second))
}

// A snapshot that keeps an agent's state keeps its StateSince; one that
// changes it restarts it; a new agent starts at the snapshot.
func TestStateSinceSnapshot(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("same", 1, "", ""), set("same", 2, working),
		start("moved", 1, "", ""), set("moved", 2, working))
	c.advance(7 * time.Second)
	if err := tr.ApplySnapshot(&harnessv1.Snapshot{Agents: []*harnessv1.AgentNode{
		{AgentId: "same", State: working, LastSeq: 2},
		{AgentId: "moved", State: idle, LastSeq: 2},
		{AgentId: "new", State: idle, LastSeq: 1},
	}}, c.now()); err != nil {
		t.Fatal(err)
	}
	v := tr.View(c.now())
	wantSince(t, v, "same", t0)
	wantSince(t, v, "moved", t0.Add(7*time.Second))
	wantSince(t, v, "new", t0.Add(7*time.Second))
}

// A lost tree's agents count from when the tree went lost, the last
// contact plus the liveness timeout, and so does View.LostSince; a live
// tree has no LostSince, and a terminal agent keeps its own StateSince.
func TestLostSince(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), start("done", 1, "", ""), finish("done", 2, stopped, ""))
	c.advance(2 * time.Second)
	tr.Heartbeat(c.now())
	v := tr.View(c.now())
	if v.Lost || !v.LostSince.IsZero() {
		t.Fatalf("live tree: Lost %v LostSince %v", v.Lost, v.LostSince)
	}
	wentLost := t0.Add(2*time.Second + DefaultLivenessTimeout)
	v = tr.View(wentLost.Add(time.Minute))
	if !v.Lost || !v.LostSince.Equal(wentLost) {
		t.Fatalf("lost tree: Lost %v LostSince %v, want %v", v.Lost, v.LostSince, wentLost)
	}
	wantState(t, v, "a", lost)
	wantSince(t, v, "a", wentLost)
	wantSince(t, v, "done", t0)
}
