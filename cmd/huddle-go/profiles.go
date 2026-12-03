package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The profile routes (IMM-2891, epic IMM-2889) at the project, organization
// and install tiers, and a project's effective profiles, as the skills'
// (skills.go). A project's are ProjectProfiles in the project, an
// organization's OrganizationProfiles under /orgs/{orgID}, the installation's
// InstallProfiles under /admin/profiles. No token holds any of them.
var (
	projectProfilesRead        = server.InProject(server.Permission{Resource: server.ProjectProfiles, Verb: server.Read})
	projectProfilesCreate      = server.InProject(server.Permission{Resource: server.ProjectProfiles, Verb: server.Create})
	projectProfilesPatch       = server.InProject(server.Permission{Resource: server.ProjectProfiles, Verb: server.Patch})
	projectProfilesDelete      = server.InProject(server.Permission{Resource: server.ProjectProfiles, Verb: server.Delete})
	organizationProfilesRead   = server.InOrganization(server.Permission{Resource: server.OrganizationProfiles, Verb: server.Read})
	organizationProfilesCreate = server.InOrganization(server.Permission{Resource: server.OrganizationProfiles, Verb: server.Create})
	organizationProfilesPatch  = server.InOrganization(server.Permission{Resource: server.OrganizationProfiles, Verb: server.Patch})
	organizationProfilesDelete = server.InOrganization(server.Permission{Resource: server.OrganizationProfiles, Verb: server.Delete})
	installProfilesRead        = server.Permission{Resource: server.InstallProfiles, Verb: server.Read}
	installProfilesCreate      = server.Permission{Resource: server.InstallProfiles, Verb: server.Create}
	installProfilesPatch       = server.Permission{Resource: server.InstallProfiles, Verb: server.Patch}
	installProfilesDelete      = server.Permission{Resource: server.InstallProfiles, Verb: server.Delete}
)

const profileTokenNote = "every token (project, organization and install) is refused."

const profileBodyDesc = "The body is the whole profile: name, an optional description, an optional provider_id with its model (both or neither), an optional allowed_tools list and a system_prompt. The model must be allowed by the provider, and for a project profile by the project's allowed_providers (422 otherwise); allowed_tools must be valid tool names (422). 409 for a name this tier already has. Writes an audit event (kind profile). "

// registerProfiles registers the profile routes of the three tiers.
func registerProfiles(router *server.Router, a *server.ProfileAPI) error {
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "list-project-profiles", Method: http.MethodGet, Path: server.ProjectProfilesPath,
			Summary:     "List a project's profiles",
			Description: "The profiles at this tier, by name. " + "Needs ProjectProfiles: Read in the project (a Project Manager); " + profileTokenNote,
			Tags:        []string{"project-profiles"}, Permission: projectProfilesRead,
		}, a.ListProject),
		server.Register(router, server.Operation{
			OperationID: "create-project-profile", Method: http.MethodPost, Path: server.ProjectProfilesPath,
			Summary:     "Create a profile for project",
			Description: profileBodyDesc + "Needs ProjectProfiles: Create in the project (a Project Manager); " + profileTokenNote,
			Tags:        []string{"project-profiles"}, Permission: projectProfilesCreate, DefaultStatus: http.StatusCreated,
		}, a.CreateProject),
		server.Register(router, server.Operation{
			OperationID: "get-project-profile", Method: http.MethodGet, Path: server.ProjectProfilePath,
			Summary:     "Read one of a project's profiles",
			Description: "The profile. 404 for a profile this tier does not have: another project's, another organization's and another tier's are not found here. " + "Needs ProjectProfiles: Read in the project (a Project Manager); " + profileTokenNote,
			Tags:        []string{"project-profiles"}, Permission: projectProfilesRead,
		}, a.GetProject),
		server.Register(router, server.Operation{
			OperationID: "replace-project-profile", Method: http.MethodPut, Path: server.ProjectProfilePath,
			Summary:     "Replace one of a project's profiles",
			Description: "Replaces every editable field, so send the whole profile. A rename is 409 if the new name is taken. " + profileBodyDesc + "Needs ProjectProfiles: Patch in the project (a Project Manager); " + profileTokenNote,
			Tags:        []string{"project-profiles"}, Permission: projectProfilesPatch,
		}, a.ReplaceProject),
		server.Register(router, server.Operation{
			OperationID: "delete-project-profile", Method: http.MethodDelete, Path: server.ProjectProfilePath,
			Summary:     "Remove one of a project's profiles",
			Description: "Removes the profile, and the projects' switch-offs of it, and writes an audit event (kind profile). A running session keeps what it started with. 404 as for the profile itself. " + "Needs ProjectProfiles: Delete in the project (a Project Manager); " + profileTokenNote,
			Tags:        []string{"project-profiles"}, Permission: projectProfilesDelete,
		}, a.DeleteProject),
		server.Register(router, server.Operation{
			OperationID: "list-organization-profiles", Method: http.MethodGet, Path: server.OrganizationProfilesPath,
			Summary:     "List an organization's profiles",
			Description: "The profiles at this tier, by name. " + "Needs OrganizationProfiles: Read in the organization (an Organization Admin or Owner); " + profileTokenNote,
			Tags:        []string{"organization-profiles"}, Permission: organizationProfilesRead,
		}, a.ListOrganization),
		server.Register(router, server.Operation{
			OperationID: "create-organization-profile", Method: http.MethodPost, Path: server.OrganizationProfilesPath,
			Summary:     "Create a profile for organization",
			Description: profileBodyDesc + "Needs OrganizationProfiles: Create in the organization (an Organization Admin or Owner); " + profileTokenNote,
			Tags:        []string{"organization-profiles"}, Permission: organizationProfilesCreate, DefaultStatus: http.StatusCreated,
		}, a.CreateOrganization),
		server.Register(router, server.Operation{
			OperationID: "get-organization-profile", Method: http.MethodGet, Path: server.OrganizationProfilePath,
			Summary:     "Read one of an organization's profiles",
			Description: "The profile. 404 for a profile this tier does not have: another project's, another organization's and another tier's are not found here. " + "Needs OrganizationProfiles: Read in the organization (an Organization Admin or Owner); " + profileTokenNote,
			Tags:        []string{"organization-profiles"}, Permission: organizationProfilesRead,
		}, a.GetOrganization),
		server.Register(router, server.Operation{
			OperationID: "replace-organization-profile", Method: http.MethodPut, Path: server.OrganizationProfilePath,
			Summary:     "Replace one of an organization's profiles",
			Description: "Replaces every editable field, so send the whole profile. A rename is 409 if the new name is taken. " + profileBodyDesc + "Needs OrganizationProfiles: Patch in the organization (an Organization Admin or Owner); " + profileTokenNote,
			Tags:        []string{"organization-profiles"}, Permission: organizationProfilesPatch,
		}, a.ReplaceOrganization),
		server.Register(router, server.Operation{
			OperationID: "delete-organization-profile", Method: http.MethodDelete, Path: server.OrganizationProfilePath,
			Summary:     "Remove one of an organization's profiles",
			Description: "Removes the profile, and the projects' switch-offs of it, and writes an audit event (kind profile). A running session keeps what it started with. 404 as for the profile itself. " + "Needs OrganizationProfiles: Delete in the organization (an Organization Admin or Owner); " + profileTokenNote,
			Tags:        []string{"organization-profiles"}, Permission: organizationProfilesDelete,
		}, a.DeleteOrganization),
		server.Register(router, server.Operation{
			OperationID: "list-install-profiles", Method: http.MethodGet, Path: server.AdminProfilesPath,
			Summary:     "List the installation's profiles",
			Description: "The profiles at this tier, by name. " + "Needs InstallProfiles: Read (the global Admin); " + profileTokenNote,
			Tags:        []string{"admin", "install-profiles"}, Permission: installProfilesRead,
		}, a.ListInstall),
		server.Register(router, server.Operation{
			OperationID: "create-install-profile", Method: http.MethodPost, Path: server.AdminProfilesPath,
			Summary:     "Create an install profile",
			Description: profileBodyDesc + "Needs InstallProfiles: Create (the global Admin); " + profileTokenNote,
			Tags:        []string{"admin", "install-profiles"}, Permission: installProfilesCreate, DefaultStatus: http.StatusCreated,
		}, a.CreateInstall),
		server.Register(router, server.Operation{
			OperationID: "get-install-profile", Method: http.MethodGet, Path: server.AdminProfilePath,
			Summary:     "Read one of the installation's profiles",
			Description: "The profile. 404 for a profile this tier does not have: another project's, another organization's and another tier's are not found here. " + "Needs InstallProfiles: Read (the global Admin); " + profileTokenNote,
			Tags:        []string{"admin", "install-profiles"}, Permission: installProfilesRead,
		}, a.GetInstall),
		server.Register(router, server.Operation{
			OperationID: "replace-install-profile", Method: http.MethodPut, Path: server.AdminProfilePath,
			Summary:     "Replace one of the installation's profiles",
			Description: "Replaces every editable field, so send the whole profile. A rename is 409 if the new name is taken. " + profileBodyDesc + "Needs InstallProfiles: Patch (the global Admin); " + profileTokenNote,
			Tags:        []string{"admin", "install-profiles"}, Permission: installProfilesPatch,
		}, a.ReplaceInstall),
		server.Register(router, server.Operation{
			OperationID: "delete-install-profile", Method: http.MethodDelete, Path: server.AdminProfilePath,
			Summary:     "Remove one of the installation's profiles",
			Description: "Removes the profile, and the projects' switch-offs of it, and writes an audit event (kind profile). A running session keeps what it started with. 404 as for the profile itself. " + "Needs InstallProfiles: Delete (the global Admin); " + profileTokenNote,
			Tags:        []string{"admin", "install-profiles"}, Permission: installProfilesDelete,
		}, a.DeleteInstall),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}

// registerProjectEffectiveProfiles registers a project's effective profiles
// and its switch-offs.
func registerProjectEffectiveProfiles(router *server.Router, a *server.ProfileAPI) error {
	tags := []string{"project-profiles"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "list-project-effective-profiles", Method: http.MethodGet, Path: server.ProjectEffectiveProfilesPath,
			Summary:     "List the profiles a project resolves",
			Description: "The project's effective profiles: its own, its organization's and the install's, the narrowest tier winning a name, one entry per name, each showing its tier. A profile the project switched off is listed with switched_off true. Needs ProjectProfiles: Read in the project (every member); " + profileTokenNote,
			Tags:        tags, Permission: projectProfilesRead,
		}, a.ListEffective),
		server.Register(router, server.Operation{
			OperationID: "put-project-profile-override", Method: http.MethodPut, Path: server.ProjectProfileOverridePath,
			Summary:     "Switch an inherited profile off for a project",
			Description: "For a profile the project inherits from its organization or the install (a project's own profile is deleted instead: 404 here), and that is not hidden by a nearer tier's profile of the same name (404). Switching off the organization's profile does not bring back an install profile of the same name. Idempotent. Needs ProjectProfiles: Patch in the project (a Project Manager); " + profileTokenNote,
			Tags:        tags, Permission: projectProfilesPatch,
		}, a.PutOverride),
		server.Register(router, server.Operation{
			OperationID: "delete-project-profile-override", Method: http.MethodDelete, Path: server.ProjectProfileOverridePath,
			Summary:     "Use an inherited profile in a project again",
			Description: "Removes the project's switch-off. Idempotent: 200 with the profile whether or not one was stored. 404 for a profile the project does not inherit. Needs ProjectProfiles: Patch in the project; " + profileTokenNote,
			Tags:        tags, Permission: projectProfilesPatch,
		}, a.DeleteOverride),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
