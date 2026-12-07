package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The harness image routes (IMM-2482, epic IMM-2481). The catalog is the
// global Admin's (HarnessImages, global); a project's allowed images are
// read by every member (ProjectImages: Read) and changed by a Project
// Manager and above (ProjectImages: Create, Patch, Delete), in the project.
var (
	harnessImagesRead   = server.Permission{Resource: server.HarnessImages, Verb: server.Read}
	harnessImagesCreate = server.Permission{Resource: server.HarnessImages, Verb: server.Create}
	harnessImagesPatch  = server.Permission{Resource: server.HarnessImages, Verb: server.Patch}
	harnessImagesDelete = server.Permission{Resource: server.HarnessImages, Verb: server.Delete}
	projectImagesRead   = server.InProject(server.Permission{Resource: server.ProjectImages, Verb: server.Read})
	projectImagesCreate = server.InProject(server.Permission{Resource: server.ProjectImages, Verb: server.Create})
	projectImagesPatch  = server.InProject(server.Permission{Resource: server.ProjectImages, Verb: server.Patch})
	projectImagesDelete = server.InProject(server.Permission{Resource: server.ProjectImages, Verb: server.Delete})
)

// registerHarnessImages registers the catalog and project image routes.
func registerHarnessImages(router *server.Router, a *server.HarnessImageAPI) error {
	catalog := []string{"admin", "harness-images"}
	project := []string{"project-images"}
	for _, x := range []struct {
		op server.Operation
		h  func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "list-harness-images", Method: http.MethodGet, Path: server.AdminImagesPath, Tags: catalog,
			Summary:     "List the harness image catalog",
			Description: "Every image of the instance's catalog, the builtin stock image first (its reference is the image the deploy sets, HUDDLE_LAB_CLAUDE_IMAGE), then by name. Global Admin only (HarnessImages: Read), and an install token holding it; a project token and an organization token are refused.",
			Permission:  harnessImagesRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.List) }},
		{server.Operation{
			OperationID: "create-harness-image", Method: http.MethodPost, Path: server.AdminImagesPath, Tags: catalog,
			Summary:     "Add an image to the harness image catalog",
			Description: "The reference must be digest-pinned and under the allowed registry path prefix: HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX, then one lowercase repository name component, then @sha256: and 64 hex digits; never a tag. The kubernetes driver and the agents admission policy admit the same shape. The image must keep the harness contract (built FROM the stock harness image, entrypoint unchanged, runnable as uid 10001); nothing checks that here. Before it saves, the API asks the registry (HEAD of the manifest, no retry, a few seconds) whether the digest exists. No project allows it until a Project Manager does. 422 for a malformed name, description or reference or a digest the registry does not have, 409 for a name the catalog has, 503 while no prefix is set or when the registry could not be asked. Global Admin only (HarnessImages: Create). Writes an instance audit event (kind image, action create).",
			Permission:  harnessImagesCreate, DefaultStatus: http.StatusCreated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Create) }},
		{server.Operation{
			OperationID: "patch-harness-image", Method: http.MethodPatch, Path: server.AdminImagePath, Tags: catalog,
			Summary:     "Edit a catalog image",
			Description: "Name, description and reference, each omitted to keep it. A new reference follows the create rules, including the registry check (422 for a digest the registry does not have, 503 when it could not be asked), and applies from each project's next launch with the image. The stock image's reference is the deploy's and cannot be set (422). 404 for no such image, 409 for a name the catalog has. Global Admin only (HarnessImages: Patch). Writes an instance audit event (kind image, action patch) when anything changed.",
			Permission:  harnessImagesPatch,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Patch) }},
		{server.Operation{
			OperationID: "delete-harness-image", Method: http.MethodDelete, Path: server.AdminImagePath, Tags: catalog,
			Summary:     "Delete a catalog image",
			Description: "409 for the stock image, and for an image any project allows (the answer says how many, never which): each project's managers remove it first. 404 for no such image. Global Admin only (HarnessImages: Delete). Writes an instance audit event (kind image, action delete).",
			Permission:  harnessImagesDelete,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Delete) }},
		{server.Operation{
			OperationID: "list-harness-image-audit-events", Method: http.MethodGet, Path: server.AdminImageAuditEventsPath, Tags: catalog,
			Summary:     "List the changes to the harness image catalog",
			Description: "Newest first, at most 100: who created, edited or deleted which image, with what changed. Kept after the image is deleted. Global Admin only (HarnessImages: Read), and an install token holding it; a project token and an organization token are refused.",
			Permission:  harnessImagesRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.AuditEvents) }},
		{server.Operation{
			OperationID: "list-project-images", Method: http.MethodGet, Path: server.ProjectImagesPath, Tags: project,
			Summary:     "List the images a project allows",
			Description: "The catalog images the project's conversations may run, the default first, and the default's id: what a new conversation runs when it does not choose. Every project allows the stock image as its default until a manager changes it. Needs ProjectImages: Read in the project (every member); every token (project, organization and install) is refused.",
			Permission:  projectImagesRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.ListProject) }},
		{server.Operation{
			OperationID: "list-project-image-catalog", Method: http.MethodGet, Path: server.ProjectImagesCatalogPath, Tags: project,
			Summary:     "List the catalog for a project's image picker",
			Description: "Every catalog image, each marked allowed or not in the project, for the managers who choose. Needs ProjectImages: Create in the project (a Project Manager and above); every token (project, organization and install) is refused.",
			Permission:  projectImagesCreate,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Catalog) }},
		{server.Operation{
			OperationID: "allow-project-image", Method: http.MethodPost, Path: server.ProjectImagesPath, Tags: project,
			Summary:     "Allow a catalog image in a project",
			Description: "New conversations of the project may run it; it is not the default until set. 404 for no such catalog image, 409 for one the project allows. Needs ProjectImages: Create in the project (a Project Manager and above); every token (project, organization and install) is refused. Writes an audit event (kind image, action enable).",
			Permission:  projectImagesCreate, DefaultStatus: http.StatusCreated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Allow) }},
		{server.Operation{
			OperationID: "remove-project-image", Method: http.MethodDelete, Path: server.ProjectImagePath, Tags: project,
			Summary:     "Remove an image from a project",
			Description: "New conversations can no longer choose it; a running conversation finishes on the image it started with. 409 for the default: make another image the default first. 404 for an image the project does not allow. Needs ProjectImages: Delete in the project (a Project Manager and above); every token (project, organization and install) is refused. Writes an audit event (kind image, action disable).",
			Permission:  projectImagesDelete,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Remove) }},
		{server.Operation{
			OperationID: "set-project-default-image", Method: http.MethodPut, Path: server.ProjectImageDefaultPath, Tags: project,
			Summary:     "Set a project's default image",
			Description: "What a new conversation runs when it does not choose, an API client's included. The image must be one the project allows (404 otherwise). Setting the current default changes nothing. Needs ProjectImages: Patch in the project (a Project Manager and above); every token (project, organization and install) is refused. Writes an audit event (kind image, action default).",
			Permission:  projectImagesPatch,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.SetDefault) }},
	} {
		if err := x.h(router, x.op); err != nil {
			return err
		}
	}
	return nil
}

// registerResourceCeiling registers the install's resource ceiling routes
// (IMM-3094): the most a profile or workflow step may raise a pod's resources
// to. The global Admin's, under the catalog's rights.
func registerResourceCeiling(router *server.Router, a *server.ResourceCeilingAPI) error {
	tags := []string{"admin", "harness-images"}
	if err := server.Register(router, server.Operation{
		OperationID: "get-resource-ceiling", Method: http.MethodGet, Path: server.AdminResourceCeilingPath, Tags: tags,
		Summary:     "Read the ceiling on profile and step resources",
		Description: "The most memory limit, memory request and cpu limit a profile or a workflow step may set; an empty field has no ceiling, and then an override may not go above the launch image's own value. A launch clamps an override above its ceiling and a save refuses it (422). Global Admin only (HarnessImages: Read), and an install token holding it; a project token and an organization token are refused.",
		Permission:  harnessImagesRead,
	}, a.Get); err != nil {
		return err
	}
	return server.Register(router, server.Operation{
		OperationID: "set-resource-ceiling", Method: http.MethodPut, Path: server.AdminResourceCeilingPath, Tags: tags,
		Summary:     "Set the ceiling on profile and step resources",
		Description: "Replaces all three fields; an omitted or empty one clears its ceiling. Kubernetes quantities, at most 8Gi of memory and 4 cpu, and a memory request no more than the memory limit when both are set. Applies to profiles and steps saved afterwards and to every launch from now on. Global Admin only (HarnessImages: Patch).",
		Permission:  harnessImagesPatch,
	}, a.Set)
}
