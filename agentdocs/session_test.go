package agentdocs

import (
	"strings"
	"testing"
)

// A lone carriage return in the criteria is a line break: every line is
// quoted, so none can start a raw heading in session.md (IMM-3058).
func TestRenderGoalQuotesEveryLineOfCriteriaWithALoneCR(t *testing.T) {
	got := RenderSession(SessionFacts{Goal: &GoalFact{Objective: "o", Criteria: "a\r# Injected\r\nb\nc"}})
	for _, l := range strings.Split(got, "\n") {
		if strings.Contains(l, "Injected") && !strings.HasPrefix(l, "  > ") {
			t.Fatalf("line %q is not quoted", l)
		}
	}
	if strings.ContainsRune(got, '\r') {
		t.Fatal("a raw carriage return reached session.md")
	}
	for _, want := range []string{"  > a\n", "  > # Injected\n", "  > b\n", "  > c\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

// IMM-3075. Killed by: dropping the NoReport branch (the sentence names a tool
// the harness lacks) or dropping the full tool name (the model sees it as
// mcp__huddle_goal__goal_report).
func TestRenderGoalNamesTheToolAsTheModelSeesItOrOmitsIt(t *testing.T) {
	with := RenderSession(SessionFacts{Goal: &GoalFact{Objective: "o"}})
	if !strings.Contains(with, "mcp__huddle_goal__goal_report") {
		t.Errorf("goal section lacks the full tool name:\n%s", with)
	}
	without := RenderSession(SessionFacts{Goal: &GoalFact{Objective: "o", NoReport: true}})
	if strings.Contains(without, "goal_report") || !strings.Contains(without, "Objective: o") {
		t.Errorf("a harness without the tool: want the goal and no mention of goal_report:\n%s", without)
	}
}

// IMM-3099. Killed by: writing the section unconditionally, dropping it for a
// launch with repositories, or dropping the push-and-fetch handoff sentence.
func TestRenderIsolationOnlyWithARepositoryWorkspace(t *testing.T) {
	without := RenderSession(SessionFacts{})
	if strings.Contains(without, "## Isolation") {
		t.Fatalf("a launch with no repositories got the section:\n%s", without)
	}
	got := RenderSession(SessionFacts{Repos: []string{"/repos/huddle"}})
	for _, want := range []string{"\n## Isolation\n", "/repos/huddle", "own /repos", "push a branch to origin", "git fetch", "Never report a local path or an unpushed sha"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}
