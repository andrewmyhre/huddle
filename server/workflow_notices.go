package server

import "fmt"

// The workflow notice codes (IMM-3093). A step is its own session, so the
// notices are stored in the stream of the session of the step they are about:
// the run's start (with its inputs) and the step's start in the step's first
// session, the answer taken and the next step when the step ends, and the
// run's completion in the last one. The UI shows each as its own element.
const (
	NoticeWorkflowRunStarted   = "workflow_run_started"
	NoticeWorkflowStepStarted  = "workflow_step_started"
	NoticeWorkflowStepAnswered = "workflow_step_answered"
	NoticeWorkflowRunFinished  = "workflow_run_finished"
)

// maxNoticeInputValue is the longest input value a run-start notice carries.
const maxNoticeInputValue = 500

// maxNoticeAnswer is the longest answer a step notice carries; maxNoticeReason
// the longest failure reason.
const (
	maxNoticeAnswer = 500
	maxNoticeReason = 500
)

// WorkflowNoticeInput is one input a run started with.
type WorkflowNoticeInput struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// WorkflowNotice is the structured part of a workflow notice; each code sets
// the fields it needs.
type WorkflowNotice struct {
	Workflow   string                `json:"workflow,omitempty"`
	Step       string                `json:"step,omitempty"`
	StepNumber int                   `json:"step_number,omitempty"`
	StepCount  int                   `json:"step_count,omitempty"`
	Answer     string                `json:"answer,omitempty"`
	NextStep   string                `json:"next_step,omitempty"`
	Inputs     []WorkflowNoticeInput `json:"inputs,omitempty"`
	Outcome    string                `json:"outcome,omitempty"`
	StepsRun   int                   `json:"steps_run,omitempty"`
	// Reason is why a run ended failed or cancelled.
	Reason string `json:"reason,omitempty"`
}

func stepStartNotices(snap WorkflowRunSnapshot, inputs map[string]string, step *RunSnapshotStep, first bool) []SessionNotice {
	var out []SessionNotice
	if first {
		var in []WorkflowNoticeInput
		for _, d := range snap.Inputs {
			if v, ok := inputs[d.Name]; ok && v != "" {
				in = append(in, WorkflowNoticeInput{Label: d.Label, Value: v})
			}
		}
		out = append(out, SessionNotice{
			Code: NoticeWorkflowRunStarted, Text: "Workflow run started: " + snap.Name,
			Workflow: &WorkflowNotice{Workflow: snap.Name, Inputs: in},
		})
	}
	n := step.Position + 1
	out = append(out, SessionNotice{
		Code: NoticeWorkflowStepStarted, Text: fmt.Sprintf("Step %d of %d: %s", n, len(snap.Steps), step.Name),
		Workflow: &WorkflowNotice{Workflow: snap.Name, Step: step.Name, StepNumber: n, StepCount: len(snap.Steps)},
	})
	return out
}

// stepAnsweredNotice: next is nil when the answer ends the run.
func stepAnsweredNotice(snap WorkflowRunSnapshot, step *RunSnapshotStep, answer string, next *RunSnapshotStep) SessionNotice {
	if answer == "" {
		answer = "Any"
	}
	w := &WorkflowNotice{Workflow: snap.Name, Step: step.Name, Answer: answer}
	if next != nil {
		w.NextStep = next.Name
	}
	return SessionNotice{Code: NoticeWorkflowStepAnswered, Text: answeredText(w), Workflow: w}
}

// answeredText is the text of an answered notice, from its fields.
func answeredText(w *WorkflowNotice) string {
	if w.NextStep != "" {
		return "Answer: " + w.Answer + ", next: " + w.NextStep
	}
	return "Answer: " + w.Answer + ", the run ends"
}

// finishedText is the text of a run-finished notice, from its fields.
func finishedText(w *WorkflowNotice) string {
	text := "Workflow run " + w.Outcome + ": " + w.Workflow
	if w.Reason != "" {
		text += " (" + w.Reason + ")"
	}
	return text
}

// runFinishedNotice: status is the run's final status (finished, failed or
// cancelled); the reason is kept for the last two.
func runFinishedNotice(name, status, reason string, stepsRun int) SessionNotice {
	if status == RunFinished {
		reason = ""
	}
	w := &WorkflowNotice{Workflow: name, Outcome: status, StepsRun: stepsRun, Reason: reason}
	return SessionNotice{Code: NoticeWorkflowRunFinished, Text: finishedText(w), Workflow: w}
}

// scrubbed is n with every text of it passed through scrub, the secret
// scrubbing a session's stored events get: a notice carries run inputs, a
// step's answer and a failure reason, any of which can hold a secret. The
// caps apply after the redaction, so a secret that straddles a cap is
// redacted whole first; the text of an answered or finished notice is then
// rebuilt from the capped fields.
func (n SessionNotice) scrubbed(scrub labScrubber) SessionNotice {
	n.Text = scrub.text(n.Text)
	if n.Workflow == nil {
		return n
	}
	w := *n.Workflow
	for _, p := range []*string{&w.Workflow, &w.Step, &w.Answer, &w.NextStep, &w.Reason} {
		*p = scrub.text(*p)
	}
	if w.Inputs != nil {
		in := make([]WorkflowNoticeInput, len(w.Inputs))
		for i, x := range w.Inputs {
			in[i] = WorkflowNoticeInput{Label: scrub.text(x.Label), Value: cutRunes(scrub.text(x.Value), maxNoticeInputValue)}
		}
		w.Inputs = in
	}
	switch n.Code {
	case NoticeWorkflowStepAnswered:
		w.Answer = cutRunes(w.Answer, maxNoticeAnswer)
		n.Text = answeredText(&w)
	case NoticeWorkflowRunFinished:
		w.Reason = cutRunes(w.Reason, maxNoticeReason)
		n.Text = finishedText(&w)
	}
	n.Workflow = &w
	return n
}
