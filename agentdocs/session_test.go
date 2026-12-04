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
