package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The Admin's directory (IMM-2931): every organization, project and session
// and the people in each, read-only and metadata only, for the global Admin
// who holds no role in any of them. One permission, InstallDirectory: Read,
// held by the Admin and by no organization role, project role or token; the
// handlers refuse a token too. Every list is audited in the instance's audit
// (kind directory, action list).
var installDirectoryRead = server.Permission{Resource: server.InstallDirectory, Verb: server.Read}

const directoryNote = " Read-only and metadata only: never a transcript, message, event, file, prompt or secret (reading a session stays behind the project roles). Paged: pass nextCursor as cursor. Writes an audit event in the instance's audit (kind directory, action list). Global Admin only (InstallDirectory: Read); every token (project, organization and install) is refused."

// registerDirectory registers the directory routes.
func registerDirectory(router *server.Router, a *server.DirectoryAPI) error {
	tags := []string{"admin", "directory"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "list-directory-organizations", Method: http.MethodGet, Path: server.AdminDirectoryOrganizationsPath,
			Summary:     "List every organization with its project and member counts",
			Description: "Every organization on the instance by slug, with its id, name, creation time and how many projects and members it has." + directoryNote,
			Tags:        tags, Permission: installDirectoryRead,
		}, a.ListOrganizations),
		server.Register(router, server.Operation{
			OperationID: "list-directory-organization-members", Method: http.MethodGet, Path: server.AdminDirectoryOrgMembersPath,
			Summary:     "List the people who hold a role in an organization",
			Description: "One row per person and role bound in the organization itself, by person then role. A person whose role is only in one of its projects is listed under that project. 404 for an organization that does not exist." + directoryNote,
			Tags:        tags, Permission: installDirectoryRead,
		}, a.ListOrganizationMembers),
		server.Register(router, server.Operation{
			OperationID: "list-directory-projects", Method: http.MethodGet, Path: server.AdminDirectoryProjectsPath,
			Summary:     "List every project with its member and session counts",
			Description: "Every project of every organization, by organization name, organization id, project name and project id, with its organization and how many members and sessions it has. Filter with organizationId." + directoryNote,
			Tags:        tags, Permission: installDirectoryRead,
		}, a.ListProjects),
		server.Register(router, server.Operation{
			OperationID: "list-directory-project-members", Method: http.MethodGet, Path: server.AdminDirectoryProjectMembersPath,
			Summary:     "List the people who hold a role in a project",
			Description: "One row per person and role bound in the project, by person then role. 404 for a project that does not exist." + directoryNote,
			Tags:        tags, Permission: installDirectoryRead,
		}, a.ListProjectMembers),
		server.Register(router, server.Operation{
			OperationID: "list-directory-sessions", Method: http.MethodGet, Path: server.AdminDirectorySessionsPath,
			Summary:     "List every session with its project, organization, state and last activity",
			Description: "Every session of every project, newest activity first, with its title, state, project, organization, who started it and when it last changed. Filter with organizationId, projectId and state." + directoryNote,
			Tags:        tags, Permission: installDirectoryRead,
		}, a.ListSessions),
		server.Register(router, server.Operation{
			OperationID: "list-directory-session-participants", Method: http.MethodGet, Path: server.AdminDirectorySessionParticipantsPath,
			Summary:     "List the people in a session",
			Description: "The owner, the joined and the invited, by person, each with their role and state. A person who left or declined is not listed. 404 for a session that does not exist." + directoryNote,
			Tags:        tags, Permission: installDirectoryRead,
		}, a.ListSessionParticipants),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
