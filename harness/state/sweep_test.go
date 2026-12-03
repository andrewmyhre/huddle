// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package state

import (
	"fmt"
	"testing"
	"time"
)

// Sweeping finished sub-agents (IMM-2584).

func ids(tr *Tree, c *clock) []string {
	var out []string
	var walk func([]*Node)
	walk = func(ns []*Node) {
		for _, n := range ns {
			out = append(out, n.ID)
			walk(n.Children)
		}
	}
	walk(tr.View(c.now()).Roots)
	return out
}

func same(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSweepRemovesFinishedSubAgentsAfterTheWindow(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("main", 1, "", ""), start("a", 1, "main", "t"), start("b", 1, "main", "t2"),
		finish("a", 2, stopped, ""), finish("b", 2, failed, "boom"))
	c.advance(FinishedAgentTTL - time.Nanosecond)
	if n := tr.Sweep(c.now()); n != 0 || !same(ids(tr, c), []string{"main", "a", "b"}) {
		t.Fatalf("before the window: removed %d, ids %v", n, ids(tr, c))
	}
	c.advance(time.Nanosecond)
	if n := tr.Sweep(c.now()); n != 2 || !same(ids(tr, c), []string{"main"}) {
		t.Fatalf("at the window: removed %d, ids %v", n, ids(tr, c))
	}
	if _, ok := tr.streams["a"]; ok {
		t.Fatal("the swept agent's stream is kept")
	}
}

func TestSweepNeverRemovesMainOrRunningAgents(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("main", 1, "", ""), start("run", 1, "main", "t"), finish("main", 2, stopped, ""))
	c.advance(100 * FinishedAgentTTL)
	if n := tr.Sweep(c.now()); n != 0 || !same(ids(tr, c), []string{"main", "run"}) {
		t.Fatalf("removed %d, ids %v", n, ids(tr, c))
	}
	// A finished root with nothing under it stays too.
	solo, c2 := newTree(t)
	mustApply(t, solo, c2, start("main", 1, "", ""), finish("main", 2, stopped, ""))
	c2.advance(100 * FinishedAgentTTL)
	if n := solo.Sweep(c2.now()); n != 0 || !same(ids(solo, c2), []string{"main"}) {
		t.Fatalf("lone root: removed %d, ids %v", n, ids(solo, c2))
	}
}

func TestSweepKeepsAFinishedParentUntilItsChildrenGo(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("main", 1, "", ""), start("p", 1, "main", "t"), start("k", 1, "p", "t2"), finish("p", 2, stopped, ""))
	c.advance(2 * FinishedAgentTTL)
	if n := tr.Sweep(c.now()); n != 0 {
		t.Fatalf("a parent of a running child was removed (%d)", n)
	}
	mustApply(t, tr, c, finish("k", 2, stopped, ""))
	c.advance(FinishedAgentTTL - time.Second)
	if n := tr.Sweep(c.now()); n != 0 {
		t.Fatalf("removed %d before the child's window", n)
	}
	c.advance(time.Second)
	if n := tr.Sweep(c.now()); n != 2 || !same(ids(tr, c), []string{"main"}) {
		t.Fatalf("removed %d, ids %v", n, ids(tr, c))
	}
}

func TestSweepKeepsAnAgentWithAHeldRequest(t *testing.T) {
	for _, name := range []string{"permission", "question"} {
		tr, c := newTree(t)
		mustApply(t, tr, c, start("main", 1, "", ""), start("a", 1, "main", "t"), finish("a", 2, stopped, ""))
		a := tr.agents["a"]
		if name == "permission" {
			a.permissions = []*PermissionRequest{{RequestID: "r"}}
		} else {
			a.questions = []*QuestionRequest{{RequestID: "q"}}
		}
		c.advance(2 * FinishedAgentTTL)
		if n := tr.Sweep(c.now()); n != 0 {
			t.Fatalf("%s: removed an agent holding a request", name)
		}
		a.permissions, a.questions = nil, nil
		if n := tr.Sweep(c.now()); n != 1 {
			t.Fatalf("%s: removed %d once cleared, want 1", name, n)
		}
	}
}

func TestSweepBoundsMemoryOverManySubAgents(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("main", 1, "", ""))
	for i := 0; i < 5000; i++ {
		id := fmt.Sprintf("s%d", i)
		mustApply(t, tr, c, start(id, 1, "main", id), finish(id, 2, stopped, ""))
		c.advance(30 * time.Second)
		tr.Sweep(c.now())
		if len(tr.agents) > 2+int(FinishedAgentTTL/(30*time.Second)) || len(tr.streams) > len(tr.agents) {
			t.Fatalf("after %d sub-agents: %d agents, %d streams", i+1, len(tr.agents), len(tr.streams))
		}
	}
}
