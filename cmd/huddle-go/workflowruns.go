package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The workflow run routes (IMM-3034, epic IMM-3032): a project's runs of its
// organization's workflows under /projects/{projectID}/workflow-runs. Unlike
// the authoring routes these are PROJECT routes: Workflows: Run starts and
// cancels a run, WorkflowRuns: Read lists and reads them. The Contributor and
// every role that inherits it hold both; the organization-scoped Workflow
// Manager holds neither (docs/roles.md).
// No project, organization or install token holds either, and every handler refuses one; a personal token (IMM-3079) is not a token to the handlers and passes with its run_workflows scope.
var (
	workflowsRunInProject  = server.InProject(server.Permission{Resource: server.Workflows, Verb: server.Run})
	workflowsReadInProject = server.InProject(server.Permission{Resource: server.Workflows, Verb: server.Read})
	workflowRunsRead       = server.InProject(server.Permission{Resource: server.WorkflowRuns, Verb: server.Read})
)

const (
	workflowRunReadNeeds = " in the project (every member: a Contributor and above); every project, organization and install token is refused (a personal token with run_workflows is not, and is decided as its user)."
	workflowRunNeeds     = " in the project (every member: a Contributor and above); every project, organization and install token is refused (a personal token with run_workflows is not, and is decided as its user)."
)

// registerWorkflowRuns registers the workflow run routes.
func registerWorkflowRuns(router *server.Router, a *server.WorkflowRunAPI) error {
	tags := []string{"workflows"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "list-project-workflows", Method: http.MethodGet, Path: server.ProjectWorkflowsPath,
			Summary:     "List the workflows a project can run",
			Description: "The project's organization's workflows by name, each with its declared inputs and without its steps, for the project's Run form. This is the project-scoped counterpart of the organization's list: a person bound in the project only (a Contributor) reaches this and not that. Needs Workflows: Read" + workflowRunReadNeeds,
			Tags:        tags, Permission: workflowsReadInProject,
		}, a.ListWorkflows),
		server.Register(router, server.Operation{
			OperationID: "list-workflow-runs", Method: http.MethodGet, Path: server.ProjectWorkflowRunsPath,
			Summary:     "List a project's workflow runs",
			Description: "The project's runs, newest first, without their snapshots; workflow_id narrows it to one workflow and status to one status, limit (1 to 200, default 50) bounds it, and before (the next_before of the last page) pages to older runs. Everyone who may read runs in the project sees every run, not only their own. Needs WorkflowRuns: Read" + workflowRunReadNeeds,
			Tags:        tags, Permission: workflowRunsRead,
		}, a.List),
		server.Register(router, server.Operation{
			OperationID: "start-workflow-run", Method: http.MethodPost, Path: server.ProjectWorkflowRunsPath,
			Summary:     "Start a run of a workflow in the project",
			Description: "Stores a pending run of one of the project's organization's workflows, with a snapshot of the workflow as it is now: later edits do not change the run. This does not execute anything yet: the run stays pending until the engine picks it up. 422 for a workflow with a no_exit warning (a loop with no way out) or no steps, with each warning as a detail of the error (location kind:step_id, and the message); an unreachable step does not stop a run. 422 for an input the workflow does not declare and for a required input that is missing or blank. 404 for a workflow another organization has. permission_mode (IMM-3235) starts every step session of the run and of its child runs in ask, accept_edits or auto; omitted, each takes the project's effective default. accept_edits and auto also need PermissionRules: Create in the project (403 otherwise; a personal token may name only ask), checked again as each step session starts, which caps a starter who lost it to ask. Needs Workflows: Run" + workflowRunNeeds,
			Tags:        tags, Permission: workflowsRunInProject, DefaultStatus: http.StatusCreated,
		}, a.Start),
		server.Register(router, server.Operation{
			OperationID: "get-workflow-run", Method: http.MethodGet, Path: server.ProjectWorkflowRunPath,
			Summary:     "Read one workflow run",
			Description: "The run with its snapshot and the executions of its steps in the order they ran, each with its answer, structured output and session id. 404 for a run of another project. Needs WorkflowRuns: Read" + workflowRunReadNeeds,
			Tags:        tags, Permission: workflowRunsRead,
		}, a.Get),
		server.Register(router, server.Operation{
			OperationID: "cancel-workflow-run", Method: http.MethodPost, Path: server.ProjectWorkflowRunCancelPath,
			Summary:     "Cancel a workflow run",
			Description: "Marks a pending or running run, and its unfinished step executions, cancelled, and tells the engine to stop the current step. 409 for a run that has already finished, failed or been cancelled. 404 for a run of another project. Needs Workflows: Run" + workflowRunNeeds,
			Tags:        tags, Permission: workflowsRunInProject,
		}, a.Cancel),
		server.Register(router, server.Operation{
			OperationID: "answer-workflow-gate", Method: http.MethodPost, Path: server.ProjectWorkflowGateAnswerPath,
			Summary:     "Answer an approval gate of a workflow run",
			Description: "Answers a waiting approval gate (step_kind approval, status waiting): answer_id picks one of the gate's declared answers, comment is feedback for the steps after it (at most 10000 characters), and output gives a value for each field the gate declares (a field left out is stored empty). The gate's stored output is {answer, output: {comment, <fields>}, answered_by}, and the branch follows the chosen answer's links. The first answer wins: 409 when the execution is not a waiting gate of a run that is still open, including a second answer. 422 for an answer that is not one of the gate's, a comment over 10000 characters, or a value that does not match its declared field. 404 for a run or execution of another project. Needs Workflows: Run" + workflowRunNeeds,
			Tags:        tags, Permission: workflowsRunInProject,
		}, a.AnswerGate),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
