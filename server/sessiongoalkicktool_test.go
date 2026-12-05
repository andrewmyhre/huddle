package server

import (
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
