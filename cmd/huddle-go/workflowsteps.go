package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The workflow step routes (IMM-2029, epic IMM-1997): a workflow's steps under
// /orgs/{orgID}/workflows/{workflowID}/steps. WorkflowSteps is organization-
// scoped here, as Workflows is (IMM-2028): the Workflow Manager and the
// Organization Owner hold every verb, the Organization Manager and Admin hold
// Read only (inherited from Contributor), and no project, organization or install token holds any of it (a personal token with manage_workflows reaches it, as its user, IMM-3079).
var (
	workflowStepsRead   = server.InOrganization(server.Permission{Resource: server.WorkflowSteps, Verb: server.Read})
	workflowStepsCreate = server.InOrganization(server.Permission{Resource: server.WorkflowSteps, Verb: server.Create})
	workflowStepsPatch  = server.InOrganization(server.Permission{Resource: server.WorkflowSteps, Verb: server.Patch})
	workflowStepsDelete = server.InOrganization(server.Permission{Resource: server.WorkflowSteps, Verb: server.Delete})
	// The links between steps (IMM-2030): write them with WorkflowLink, read
	// them with WorkflowSteps: Read (the roles table has no WorkflowLink read).
	workflowLinkCreate = server.InOrganization(server.Permission{Resource: server.WorkflowLink, Verb: server.Create})
	workflowLinkDelete = server.InOrganization(server.Permission{Resource: server.WorkflowLink, Verb: server.Delete})
)

// registerWorkflowSteps registers the workflow step routes.
func registerWorkflowSteps(router *server.Router, a *server.WorkflowStepAPI) error {
	tags := []string{"workflows"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "list-workflow-steps", Method: http.MethodGet, Path: server.WorkflowStepsPath,
			Summary:     "List a workflow's steps",
			Description: "The workflow's steps in order. 404 for a workflow another organization has. Needs WorkflowSteps: Read" + workflowReadNeeds,
			Tags:        tags, Permission: workflowStepsRead,
		}, a.List),
		server.Register(router, server.Operation{
			OperationID: "list-workflow-step-options", Method: http.MethodGet, Path: server.WorkflowStepOptionsPath,
			Summary:     "List the skill and profile names a workflow step may use",
			Description: "Names only: the organization's skills and profiles and the install's, sorted, each name once, with no id, description, bundle, model or tool. It is for the step editor's Skill and Profile fields, so the role that writes steps need not read the full lists. 404 for an organization that does not exist. Needs WorkflowSteps: Patch" + workflowWriteNeeds,
			Tags:        tags, Permission: workflowStepsPatch,
		}, a.Options),
		server.Register(router, server.Operation{
			OperationID: "create-workflow-step", Method: http.MethodPost, Path: server.WorkflowStepsPath,
			Summary:     "Add a step to a workflow",
			Description: "Adds a step after the last one: a name, a prompt, the answers it declares and optionally the name of a skill. Every step also has an implicit Any output, so an answer named Any is refused. 422 for a blank or over-long name, a prompt over 20000 characters, a blank, over-long, repeated or reserved answer, more than 20 answers or a skill that is not a skill name; 409 for a name the workflow already has (ignoring case). Needs WorkflowSteps: Create" + workflowWriteNeeds,
			Tags:        tags, Permission: workflowStepsCreate, DefaultStatus: http.StatusCreated,
		}, a.Create),
		server.Register(router, server.Operation{
			OperationID: "get-workflow-step", Method: http.MethodGet, Path: server.WorkflowStepPath,
			Summary:     "Read one workflow step",
			Description: "The step. 404 for one of another workflow or organization. Needs WorkflowSteps: Read" + workflowReadNeeds,
			Tags:        tags, Permission: workflowStepsRead,
		}, a.Get),
		server.Register(router, server.Operation{
			OperationID: "patch-workflow-step", Method: http.MethodPatch, Path: server.WorkflowStepPath,
			Summary:     "Change a workflow step or move it",
			Description: "Changes the name, prompt, answers or skill, and moves the step with position; a field left out is kept. 422 and 409 as for create, and 422 for a position that is not one of the workflow's places. Needs WorkflowSteps: Patch" + workflowWriteNeeds,
			Tags:        tags, Permission: workflowStepsPatch,
		}, a.Patch),
		server.Register(router, server.Operation{
			OperationID: "set-workflow-layout", Method: http.MethodPut, Path: server.WorkflowStepsPath + "/layout",
			Summary:     "Place steps on the graph editor's canvas",
			Description: "Sets the canvas x and y of the listed steps (1 to 500, each once, from -100000 to 100000) in one request, for a drag of one card or many. It changes nothing else: not the order, and not updated_at or updated_by of the workflow or the steps, so it is not a content edit and takes no lock. All or nothing: 422 if a step is not in this workflow. Returns the workflow's steps in order. Needs WorkflowSteps: Patch" + workflowWriteNeeds,
			Tags:        tags, Permission: workflowStepsPatch,
		}, a.SetLayout),
		server.Register(router, server.Operation{
			OperationID: "delete-workflow-step", Method: http.MethodDelete, Path: server.WorkflowStepPath,
			Summary:     "Delete a workflow step",
			Description: "Removes the step; the steps after it move up one place. 404 as for read. Needs WorkflowSteps: Delete" + workflowWriteNeeds,
			Tags:        tags, Permission: workflowStepsDelete,
		}, a.Delete),
		server.Register(router, server.Operation{
			OperationID: "list-workflow-links", Method: http.MethodGet, Path: server.WorkflowLinksPath,
			Summary:     "List a workflow's step links and check its graph",
			Description: "The links between the workflow's steps, and advice on the graph: validation.ok is true when there is nothing to warn about, and validation.warnings lists an empty workflow (no_steps), steps no path from the first step reaches (unreachable) and loops with no way out (no_exit). An output with no link of its own follows the step's Any link, and when Any is not linked the output ends the run, like an explicit End link, so there is no dead-end warning. Warnings never block a write. Computed on each read. 404 for a workflow another organization has. Needs WorkflowSteps: Read" + workflowReadNeeds,
			Tags:        tags, Permission: workflowStepsRead,
		}, a.ListLinks),
		server.Register(router, server.Operation{
			OperationID: "create-workflow-link", Method: http.MethodPost, Path: server.WorkflowLinksPath,
			Summary:     "Link a step's output to the next step or to End",
			Description: "Links one output of a step, a declared answer or the implicit Any (omit answer_id), to a step of the same workflow or to End (omit to_step_id). An output has at most one link: linking it again replaces the old one. Any graph is accepted; the list route returns advice (warnings) on it. 422 for a step or answer that is not of this workflow. Needs WorkflowLink: Create" + workflowWriteNeeds,
			Tags:        tags, Permission: workflowLinkCreate, DefaultStatus: http.StatusCreated,
		}, a.CreateLink),
		server.Register(router, server.Operation{
			OperationID: "delete-workflow-link", Method: http.MethodDelete, Path: server.WorkflowLinkPath,
			Summary:     "Remove a link between workflow steps",
			Description: "Removes the link, leaving its output unlinked. 404 for a link of another workflow or organization. Needs WorkflowLink: Delete" + workflowWriteNeeds,
			Tags:        tags, Permission: workflowLinkDelete,
		}, a.DeleteLink),
		server.Register(router, server.Operation{
			OperationID: "list-workflow-groups", Method: http.MethodGet, Path: server.WorkflowGroupsPath,
			Summary:     "List a workflow's visual step groups",
			Description: "The groups, oldest first: a label and a colour each. Membership is the step's group_id. Groups are visual only and never affect a run. 404 for a workflow another organization has. Needs WorkflowSteps: Read" + workflowReadNeeds,
			Tags:        tags, Permission: workflowStepsRead,
		}, a.ListGroups),
		server.Register(router, server.Operation{
			OperationID: "create-workflow-group", Method: http.MethodPost, Path: server.WorkflowGroupsPath,
			Summary:     "Add a visual group to a workflow",
			Description: "Adds a group with a label (1 to 100 characters) and optionally a colour (default gray); put steps in it by setting their group_id. At most 50 groups per workflow. 422 for a bad label or colour or past the limit. Needs WorkflowSteps: Create" + workflowWriteNeeds,
			Tags:        tags, Permission: workflowStepsCreate, DefaultStatus: http.StatusCreated,
		}, a.CreateGroup),
		server.Register(router, server.Operation{
			OperationID: "patch-workflow-group", Method: http.MethodPatch, Path: server.WorkflowGroupPath,
			Summary:     "Rename or recolour a workflow group",
			Description: "Changes the label or colour; a field left out is kept. 404 for a group of another workflow or organization. Needs WorkflowSteps: Patch" + workflowWriteNeeds,
			Tags:        tags, Permission: workflowStepsPatch,
		}, a.PatchGroup),
		server.Register(router, server.Operation{
			OperationID: "delete-workflow-group", Method: http.MethodDelete, Path: server.WorkflowGroupPath,
			Summary:     "Delete a workflow group, keeping its steps",
			Description: "Removes the group; its steps stay, in no group. 404 as for patch. Needs WorkflowSteps: Delete" + workflowWriteNeeds,
			Tags:        tags, Permission: workflowStepsDelete,
		}, a.DeleteGroup),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
