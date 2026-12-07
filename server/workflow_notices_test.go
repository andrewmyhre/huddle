package server

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestWorkflowNoticesBuilders(t *testing.T) {
	snap := WorkflowRunSnapshot{Name: "Ship", Inputs: []WorkflowDeclaredInput{{Name: "repo", Label: "Repository"}, {Name: "opt", Label: "Optional"}},
		Steps: []RunSnapshotStep{{Name: "Review", Position: 0}, {Name: "Build", Position: 1}}}
	got := stepStartNotices(snap, map[string]string{"repo": "huddle"}, &snap.Steps[0], true)
	if len(got) != 2 || got[0].Code != NoticeWorkflowRunStarted || got[1].Code != NoticeWorkflowStepStarted {
		t.Fatalf("first step notices = %+v", got)
	}
	if in := got[0].Workflow.Inputs; len(in) != 1 || in[0].Label != "Repository" || in[0].Value != "huddle" {
		t.Fatalf("inputs = %+v", in)
	}
	if w := got[1].Workflow; w.StepNumber != 1 || w.StepCount != 2 || w.Step != "Review" || got[1].Text != "Step 1 of 2: Review" {
		t.Fatalf("step start = %+v %q", w, got[1].Text)
	}
	if later := stepStartNotices(snap, nil, &snap.Steps[1], false); len(later) != 1 || later[0].Workflow.StepNumber != 2 {
		t.Fatalf("later step notices = %+v", later)
	}
	a := stepAnsweredNotice(snap, &snap.Steps[0], "Looks fine", &snap.Steps[1])
	if a.Text != "Answer: Looks fine, next: Build" || a.Workflow.NextStep != "Build" {
		t.Fatalf("answered = %+v", a)
	}
	if e := stepAnsweredNotice(snap, &snap.Steps[1], "", nil); e.Workflow.Answer != "Any" || e.Workflow.NextStep != "" {
		t.Fatalf("ending answer = %+v", e)
	}
	if f := runFinishedNotice("Ship", RunFinished, "ignored", 2); f.Code != NoticeWorkflowRunFinished || f.Workflow.Outcome != "finished" || f.Workflow.StepsRun != 2 || f.Workflow.Reason != "" {
		t.Fatalf("finished = %+v", f)
	}
	if f := runFinishedNotice("Ship", RunFailed, "step \"Build\" failed: boom", 2); f.Workflow.Outcome != "failed" || f.Workflow.Reason != "step \"Build\" failed: boom" {
		t.Fatalf("failed = %+v", f)
	}
	long := strings.Repeat("é", 600)
	if a := stepAnsweredNotice(snap, &snap.Steps[0], long, nil); utf8.RuneCountInString(a.scrubbed(labScrubber{}).Workflow.Answer) != maxNoticeAnswer+3 {
		t.Fatalf("answer not capped: %d runes", utf8.RuneCountInString(a.scrubbed(labScrubber{}).Workflow.Answer))
	}
	sc := newLabScrubber([]byte("hunter2-secret-value"))
	n := SessionNotice{Text: "Answer: hunter2-secret-value", Workflow: &WorkflowNotice{Answer: "hunter2-secret-value", Reason: "hunter2-secret-value",
		Inputs: []WorkflowNoticeInput{{Label: "k", Value: "x hunter2-secret-value"}}}}.scrubbed(sc)
	if strings.Contains(n.Text+n.Workflow.Answer+n.Workflow.Reason+n.Workflow.Inputs[0].Value, "hunter2") {
		t.Fatalf("not scrubbed: %+v", n)
	}
}

// A secret that straddles a cap is redacted whole before the cut, so no
// prefix of it is left.
func TestWorkflowNoticesScrubBeforeCap(t *testing.T) {
	secret := "sk-straddle-0123456789-abcdef"
	sc := newLabScrubber([]byte(secret))
	ans := strings.Repeat("a", maxNoticeAnswer-10) + secret + " tail"
	for name, n := range map[string]SessionNotice{
		"answered": stepAnsweredNotice(WorkflowRunSnapshot{Name: "W"}, &RunSnapshotStep{Name: "S"}, ans, nil),
		"finished": runFinishedNotice("W", RunFailed, ans, 1),
		"started": {Code: NoticeWorkflowRunStarted, Workflow: &WorkflowNotice{
			Inputs: []WorkflowNoticeInput{{Label: "k", Value: strings.Repeat("a", maxNoticeInputValue-10) + secret}}}},
	} {
		got := n.scrubbed(sc)
		b, _ := json.Marshal(got)
		if strings.Contains(string(b), "sk-str") || strings.Contains(string(b), secret[:8]) {
			t.Errorf("%s: a secret prefix survived: %s", name, b)
		}
	}
}
