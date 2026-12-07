package server

import "testing"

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
	if f := runFinishedNotice(snap, 2); f.Code != NoticeWorkflowRunFinished || f.Workflow.Outcome != "finished" || f.Workflow.StepsRun != 2 {
		t.Fatalf("finished = %+v", f)
	}
}
