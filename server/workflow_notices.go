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
}

func stepStartNotices(snap WorkflowRunSnapshot, inputs map[string]string, step *RunSnapshotStep, first bool) []SessionNotice {
	var out []SessionNotice
	if first {
		var in []WorkflowNoticeInput
		for _, d := range snap.Inputs {
			if v, ok := inputs[d.Name]; ok && v != "" {
				in = append(in, WorkflowNoticeInput{Label: d.Label, Value: cutRunes(v, maxNoticeInputValue)})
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
	text := "Answer: " + answer
	if next != nil {
		w.NextStep = next.Name
		text += ", next: " + next.Name
	} else {
		text += ", the run ends"
	}
	return SessionNotice{Code: NoticeWorkflowStepAnswered, Text: text, Workflow: w}
}

func runFinishedNotice(snap WorkflowRunSnapshot, stepsRun int) SessionNotice {
	return SessionNotice{
		Code: NoticeWorkflowRunFinished, Text: "Workflow run finished: " + snap.Name,
		Workflow: &WorkflowNotice{Workflow: snap.Name, Outcome: "finished", StepsRun: stepsRun},
	}
}
