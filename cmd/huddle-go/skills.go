package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The skills routes (IMM-2877, epic IMM-2875) at the project, organization and
// install tiers, as the MCP servers' (routes.go, tieredmcpservers.go). A
// project's are ProjectSkills in the project, an organization's
// OrganizationSkills under /orgs/{orgID}, the installation's InstallSkills
// under /admin/skills. No token holds any of them.
var (
	projectSkillsRead        = server.InProject(server.Permission{Resource: server.ProjectSkills, Verb: server.Read})
	projectSkillsCreate      = server.InProject(server.Permission{Resource: server.ProjectSkills, Verb: server.Create})
	projectSkillsPatch       = server.InProject(server.Permission{Resource: server.ProjectSkills, Verb: server.Patch})
	projectSkillsDelete      = server.InProject(server.Permission{Resource: server.ProjectSkills, Verb: server.Delete})
	organizationSkillsRead   = server.InOrganization(server.Permission{Resource: server.OrganizationSkills, Verb: server.Read})
	organizationSkillsCreate = server.InOrganization(server.Permission{Resource: server.OrganizationSkills, Verb: server.Create})
	organizationSkillsPatch  = server.InOrganization(server.Permission{Resource: server.OrganizationSkills, Verb: server.Patch})
	organizationSkillsDelete = server.InOrganization(server.Permission{Resource: server.OrganizationSkills, Verb: server.Delete})
	installSkillsRead        = server.Permission{Resource: server.InstallSkills, Verb: server.Read}
	installSkillsCreate      = server.Permission{Resource: server.InstallSkills, Verb: server.Create}
	installSkillsPatch       = server.Permission{Resource: server.InstallSkills, Verb: server.Patch}
	installSkillsDelete      = server.Permission{Resource: server.InstallSkills, Verb: server.Delete}
)

// registerSkills registers the skill routes of the three tiers.
func registerSkills(router *server.Router, a *server.SkillAPI) error {
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "list-project-skills", Method: http.MethodGet, Path: server.ProjectSkillsPath,
			Summary:     "List a project's skills",
			Description: "The skills at this tier, by name: name, description, file count, size and bundle digest, never the bundle. " + "Needs ProjectSkills: Readin the project (a Project Manager); every token (project, organization and install) is refused.",
			Tags:        []string{"project-skills"}, Permission: projectSkillsRead,
		}, a.ListProject),
		server.Register(router, server.Operation{
			OperationID: "upload-project-skill", Method: http.MethodPost, Path: server.ProjectSkillsPath,
			Summary:     "Upload a skill to project",
			Description: uploadDesc + " 409 for a name this tier already has (re-upload with PUT .../bundle to replace it). Writes an audit event (kind skill). " + "Needs ProjectSkills: Createin the project (a Project Manager); every token (project, organization and install) is refused.",
			Tags:        []string{"project-skills"}, Permission: projectSkillsCreate, DefaultStatus: http.StatusCreated,
		}, a.UploadProject),
		server.Register(router, server.Operation{
			OperationID: "get-project-skill", Method: http.MethodGet, Path: server.ProjectSkillPath,
			Summary:     "Read one of a project's skills",
			Description: "The skill's metadata. 404 for a skill this tier does not have: another project's, another organization's and another tier's are not found here. " + "Needs ProjectSkills: Readin the project (a Project Manager); every token (project, organization and install) is refused.",
			Tags:        []string{"project-skills"}, Permission: projectSkillsRead,
		}, a.GetProject),
		server.Register(router, server.Operation{
			OperationID: "download-project-skill", Method: http.MethodGet, Path: server.ProjectSkillBundlePath,
			Summary:     "Download the bundle of one of a project's skills",
			Description: "The stored zip (application/zip), a normalised archive with SKILL.md at its root. 404 as for the skill itself. " + "Needs ProjectSkills: Readin the project (a Project Manager); every token (project, organization and install) is refused.",
			Tags:        []string{"project-skills"}, Permission: projectSkillsRead,
		}, a.DownloadProject),
		server.Register(router, server.Operation{
			OperationID: "replace-project-skill", Method: http.MethodPut, Path: server.ProjectSkillBundlePath,
			Summary:     "Replace the bundle of one of a project's skills",
			Description: uploadDesc + " There is no versioning: the new bundle replaces the old one. SKILL.md is the source of truth for the name and description, so there is no rename or describe route: a bundle whose SKILL.md names a different skill is 409 unless rename=true, which renames the skill (409 if the new name is taken). Writes an audit event (kind skill). " + "Needs ProjectSkills: Patchin the project (a Project Manager); every token (project, organization and install) is refused.",
			Tags:        []string{"project-skills"}, Permission: projectSkillsPatch,
		}, a.ReplaceProject),
		server.Register(router, server.Operation{
			OperationID: "delete-project-skill", Method: http.MethodDelete, Path: server.ProjectSkillPath,
			Summary:     "Remove one of a project's skills",
			Description: "Removes the skill and its bundle and writes an audit event (kind skill). A running session keeps what it started with. 404 as for the skill itself. " + "Needs ProjectSkills: Deletein the project (a Project Manager); every token (project, organization and install) is refused.",
			Tags:        []string{"project-skills"}, Permission: projectSkillsDelete,
		}, a.DeleteProject),
		server.Register(router, server.Operation{
			OperationID: "list-organization-skills", Method: http.MethodGet, Path: server.OrganizationSkillsPath,
			Summary:     "List an organization's skills",
			Description: "The skills at this tier, by name: name, description, file count, size and bundle digest, never the bundle. " + "Needs OrganizationSkills: Readin the organization (an Organization Admin or Owner); every token (project, organization and install) is refused.",
			Tags:        []string{"organization-skills"}, Permission: organizationSkillsRead,
		}, a.ListOrganization),
		server.Register(router, server.Operation{
			OperationID: "upload-organization-skill", Method: http.MethodPost, Path: server.OrganizationSkillsPath,
			Summary:     "Upload a skill to organization",
			Description: uploadDesc + " 409 for a name this tier already has (re-upload with PUT .../bundle to replace it). Writes an audit event (kind skill). " + "Needs OrganizationSkills: Createin the organization (an Organization Admin or Owner); every token (project, organization and install) is refused.",
			Tags:        []string{"organization-skills"}, Permission: organizationSkillsCreate, DefaultStatus: http.StatusCreated,
		}, a.UploadOrganization),
		server.Register(router, server.Operation{
			OperationID: "get-organization-skill", Method: http.MethodGet, Path: server.OrganizationSkillPath,
			Summary:     "Read one of an organization's skills",
			Description: "The skill's metadata. 404 for a skill this tier does not have: another project's, another organization's and another tier's are not found here. " + "Needs OrganizationSkills: Readin the organization (an Organization Admin or Owner); every token (project, organization and install) is refused.",
			Tags:        []string{"organization-skills"}, Permission: organizationSkillsRead,
		}, a.GetOrganization),
		server.Register(router, server.Operation{
			OperationID: "download-organization-skill", Method: http.MethodGet, Path: server.OrganizationSkillBundlePath,
			Summary:     "Download the bundle of one of an organization's skills",
			Description: "The stored zip (application/zip), a normalised archive with SKILL.md at its root. 404 as for the skill itself. " + "Needs OrganizationSkills: Readin the organization (an Organization Admin or Owner); every token (project, organization and install) is refused.",
			Tags:        []string{"organization-skills"}, Permission: organizationSkillsRead,
		}, a.DownloadOrganization),
		server.Register(router, server.Operation{
			OperationID: "replace-organization-skill", Method: http.MethodPut, Path: server.OrganizationSkillBundlePath,
			Summary:     "Replace the bundle of one of an organization's skills",
			Description: uploadDesc + " There is no versioning: the new bundle replaces the old one. SKILL.md is the source of truth for the name and description, so there is no rename or describe route: a bundle whose SKILL.md names a different skill is 409 unless rename=true, which renames the skill (409 if the new name is taken). Writes an audit event (kind skill). " + "Needs OrganizationSkills: Patchin the organization (an Organization Admin or Owner); every token (project, organization and install) is refused.",
			Tags:        []string{"organization-skills"}, Permission: organizationSkillsPatch,
		}, a.ReplaceOrganization),
		server.Register(router, server.Operation{
			OperationID: "delete-organization-skill", Method: http.MethodDelete, Path: server.OrganizationSkillPath,
			Summary:     "Remove one of an organization's skills",
			Description: "Removes the skill and its bundle and writes an audit event (kind skill). A running session keeps what it started with. 404 as for the skill itself. " + "Needs OrganizationSkills: Deletein the organization (an Organization Admin or Owner); every token (project, organization and install) is refused.",
			Tags:        []string{"organization-skills"}, Permission: organizationSkillsDelete,
		}, a.DeleteOrganization),
		server.Register(router, server.Operation{
			OperationID: "list-install-skills", Method: http.MethodGet, Path: server.AdminSkillsPath,
			Summary:     "List the installation's skills",
			Description: "The skills at this tier, by name: name, description, file count, size and bundle digest, never the bundle. " + "Needs InstallSkills: Read (the global Admin); every token (project, organization and install) is refused.",
			Tags:        []string{"admin", "install-skills"}, Permission: installSkillsRead,
		}, a.ListInstall),
		server.Register(router, server.Operation{
			OperationID: "upload-install-skill", Method: http.MethodPost, Path: server.AdminSkillsPath,
			Summary:     "Upload a skill to install",
			Description: uploadDesc + " 409 for a name this tier already has (re-upload with PUT .../bundle to replace it). Writes an audit event (kind skill). " + "Needs InstallSkills: Create (the global Admin); every token (project, organization and install) is refused.",
			Tags:        []string{"admin", "install-skills"}, Permission: installSkillsCreate, DefaultStatus: http.StatusCreated,
		}, a.UploadInstall),
		server.Register(router, server.Operation{
			OperationID: "get-install-skill", Method: http.MethodGet, Path: server.AdminSkillPath,
			Summary:     "Read one of the installation's skills",
			Description: "The skill's metadata. 404 for a skill this tier does not have: another project's, another organization's and another tier's are not found here. " + "Needs InstallSkills: Read (the global Admin); every token (project, organization and install) is refused.",
			Tags:        []string{"admin", "install-skills"}, Permission: installSkillsRead,
		}, a.GetInstall),
		server.Register(router, server.Operation{
			OperationID: "download-install-skill", Method: http.MethodGet, Path: server.AdminSkillBundlePath,
			Summary:     "Download the bundle of one of the installation's skills",
			Description: "The stored zip (application/zip), a normalised archive with SKILL.md at its root. 404 as for the skill itself. " + "Needs InstallSkills: Read (the global Admin); every token (project, organization and install) is refused.",
			Tags:        []string{"admin", "install-skills"}, Permission: installSkillsRead,
		}, a.DownloadInstall),
		server.Register(router, server.Operation{
			OperationID: "replace-install-skill", Method: http.MethodPut, Path: server.AdminSkillBundlePath,
			Summary:     "Replace the bundle of one of the installation's skills",
			Description: uploadDesc + " There is no versioning: the new bundle replaces the old one. SKILL.md is the source of truth for the name and description, so there is no rename or describe route: a bundle whose SKILL.md names a different skill is 409 unless rename=true, which renames the skill (409 if the new name is taken). Writes an audit event (kind skill). " + "Needs InstallSkills: Patch (the global Admin); every token (project, organization and install) is refused.",
			Tags:        []string{"admin", "install-skills"}, Permission: installSkillsPatch,
		}, a.ReplaceInstall),
		server.Register(router, server.Operation{
			OperationID: "delete-install-skill", Method: http.MethodDelete, Path: server.AdminSkillPath,
			Summary:     "Remove one of the installation's skills",
			Description: "Removes the skill and its bundle and writes an audit event (kind skill). A running session keeps what it started with. 404 as for the skill itself. " + "Needs InstallSkills: Delete (the global Admin); every token (project, organization and install) is refused.",
			Tags:        []string{"admin", "install-skills"}, Permission: installSkillsDelete,
		}, a.DeleteInstall),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}

// uploadDesc is what the upload and replace routes share.
const uploadDesc = "The body is multipart/form-data with one zip in the bundle field (agentskills.io: SKILL.md at its root, or inside the one folder that holds everything, with a name and a description in its frontmatter). The upload is refused for every token (project, organization and install), whatever it holds. 413 over 8 MiB, checked before the body is read; 400 with the reason for an archive or SKILL.md the rules refuse (paths that leave the folder, links, more than 200 files, 2 MiB per file, a missing or invalid name or description). Answers the skill."
