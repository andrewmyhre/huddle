package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The workflow routes (IMM-2028, epic IMM-1997): an organization's workflows
// under /orgs/{orgID}/workflows. Workflows is an organization-scoped
// permission here because docs/roles.md scopes the Workflow Manager role to
// an organization (IMM-2254). The Workflow Manager and the Organization Owner
// hold every verb; the Organization Manager and Admin hold Read only. No token
// holds any of it.
var (
	workflowsRead   = server.InOrganization(server.Permission{Resource: server.Workflows, Verb: server.Read})
	workflowsCreate = server.InOrganization(server.Permission{Resource: server.Workflows, Verb: server.Create})
	workflowsPatch  = server.InOrganization(server.Permission{Resource: server.Workflows, Verb: server.Patch})
	workflowsDelete = server.InOrganization(server.Permission{Resource: server.Workflows, Verb: server.Delete})
)

const (
	workflowReadNeeds  = " in the organization (a Workflow Manager, Organization Owner, Organization Manager or Organization Admin); every project, organization and install token is refused (a personal token with manage_workflows is not, and is decided as its user)."
	workflowWriteNeeds = " in the organization (a Workflow Manager or Organization Owner); every project, organization and install token is refused (a personal token with manage_workflows is not, and is decided as its user)."
)

// registerWorkflows registers the workflow routes.
func registerWorkflows(router *server.Router, a *server.WorkflowAPI) error {
	tags := []string{"workflows"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "list-workflows", Method: http.MethodGet, Path: server.OrganizationWorkflowsPath,
			Summary:     "List an organization's workflows",
			Description: "The organization's workflows, by name. Needs Workflows: Read" + workflowReadNeeds,
			Tags:        tags, Permission: workflowsRead,
		}, a.List),
		server.Register(router, server.Operation{
			OperationID: "create-workflow", Method: http.MethodPost, Path: server.OrganizationWorkflowsPath,
			Summary:     "Create a workflow",
			Description: "Creates an empty workflow: a name and an optional description. Steps and links are added by their own routes. 422 for a blank or over-long name or description, 409 for a name the organization already has (ignoring case). Needs Workflows: Create" + workflowWriteNeeds,
			Tags:        tags, Permission: workflowsCreate, DefaultStatus: http.StatusCreated,
		}, a.Create),
		server.Register(router, server.Operation{
			OperationID: "get-workflow", Method: http.MethodGet, Path: server.OrganizationWorkflowPath,
			Summary:     "Read one workflow",
			Description: "The workflow. 404 for one that another organization has. Needs Workflows: Read" + workflowReadNeeds,
			Tags:        tags, Permission: workflowsRead,
		}, a.Get),
		server.Register(router, server.Operation{
			OperationID: "patch-workflow", Method: http.MethodPatch, Path: server.OrganizationWorkflowPath,
			Summary:     "Rename a workflow or change its description",
			Description: "Changes the name, the description or both; a field left out is kept. 422 and 409 as for create. Needs Workflows: Patch" + workflowWriteNeeds,
			Tags:        tags, Permission: workflowsPatch,
		}, a.Patch),
		server.Register(router, server.Operation{
			OperationID: "delete-workflow", Method: http.MethodDelete, Path: server.OrganizationWorkflowPath,
			Summary:     "Delete a workflow",
			Description: "Removes the workflow. 404 as for read. Needs Workflows: Delete" + workflowWriteNeeds,
			Tags:        tags, Permission: workflowsDelete,
		}, a.Delete),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
