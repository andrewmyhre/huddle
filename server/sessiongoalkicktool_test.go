package server

import (
	"net/http"
	"strings"
	"testing"
)

type fakeGoalSess struct{ unsupported bool }

func (f fakeGoalSess) SessionGoalUnsupported() bool { return f.unsupported }

// IMM-3075. Killed by: ignoring report (the prompt names a tool the harness
// lacks), or dropping the full tool name.
func TestGoalKickPromptNamesTheToolOnlyWhenTheHarnessHasIt(t *testing.T) {
	t.Parallel()
	g := &SessionGoal{Objective: "ship", Criteria: "tests pass"}
	if p := goalKickPrompt(g, true); !strings.Contains(p, "mcp__huddle_goal__goal_report") {
		t.Errorf("prompt %q lacks the full tool name", p)
	}
	p := goalKickPrompt(g, false)
	if strings.Contains(p, "goal_report") || !strings.Contains(p, "The goal was set: ship") || !strings.Contains(p, "tests pass") {
		t.Errorf("prompt %q: want the goal and no goal_report", p)
	}
}

// Killed by: treating an unknown session (nil, or one that cannot say) as lacking the tools.
func TestGoalToolsMissingOnlyWhenKnown(t *testing.T) {
	t.Parallel()
	if goalToolsMissing(nil) || goalToolsMissing(fakeGoalSess{}) || !goalToolsMissing(fakeGoalSess{unsupported: true}) {
		t.Error("goalToolsMissing must be true only for a session that says it lacks the tools")
	}
}

const goalToolFull = "mcp__huddle_goal__goal_report"

// IMM-3075, the real wiring. Killed by: `noReport := false` in setSessionGoal
// (the unsupported case then names the tool), or ignoring the capability the
// other way round (the supported case then lacks the sentence).
func TestSetGoalSessionMdNamesTheToolOnlyForACapableHarness(t *testing.T) {
	t.Parallel()
	for _, unsupported := range []bool{true, false} {
		rig := goalRunRig(t)
		c := rig.create(t, "hi")
		rig.waitTurns(t, c.ID, 1)
		s := rig.launched(t)
		s.mu.Lock()
		s.goalUnsupported = unsupported
		s.mu.Unlock()
		if code, _ := rig.goalReq(t, http.MethodPut, c.ID, goalBody("land it", "")); code != http.StatusOK {
			t.Fatalf("set = %d", code)
		}
		var doc string
		waitUntil(t, "session.md re-rendered with the goal", func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			if len(s.ctxDocs) == 0 || !strings.Contains(s.ctxDocs[len(s.ctxDocs)-1], "Objective: land it") {
				return false
			}
			doc = s.ctxDocs[len(s.ctxDocs)-1]
			return true
		})
		if got := strings.Contains(doc, goalToolFull); got == unsupported {
			t.Errorf("unsupported=%v: session.md names the full tool = %v:\n%s", unsupported, got, doc)
		}
		if unsupported && strings.Contains(doc, "goal_report") {
			t.Errorf("session.md still mentions goal_report:\n%s", doc)
		}
	}
}

// IMM-3075, the real kick. Killed by: building the prompt with report always
// true (the unsupported case names the tool) or always false.
func TestKickPromptNamesTheToolOnlyForACapableHarness(t *testing.T) {
	t.Parallel()
	for _, unsupported := range []bool{true, false} {
		rig, c := kickRig(t, nil)
		rig.settled(t, c.ID)
		s := rig.launched(t)
		s.mu.Lock()
		s.goalUnsupported = unsupported
		s.mu.Unlock()
		if code, _ := rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship the report", "tests pass")); code != http.StatusOK {
			t.Fatalf("PUT = %d", code)
		}
		m := rig.waitTurns(t, c.ID, 2).Body.Messages[1].Message
		if !strings.Contains(m, "The goal was set: ship the report") {
			t.Errorf("kick %q lacks the goal", m)
		}
		if got := strings.Contains(m, goalToolFull); got == unsupported {
			t.Errorf("unsupported=%v: kick names the full tool = %v: %q", unsupported, got, m)
		}
		if unsupported && strings.Contains(m, "goal_report") {
			t.Errorf("kick still mentions goal_report: %q", m)
		}
	}
}
