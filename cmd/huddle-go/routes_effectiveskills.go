package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The effective-skills routes (IMM-2878) use the project permissions the
// upload routes declare (skills.go): every member reads the effective set
// (ProjectSkills: Read); switching an inherited skill off or on is a Project
// Manager's (ProjectSkills: Patch). No token holds either.
// registerProjectEffectiveSkills registers them.
func registerProjectEffectiveSkills(router *server.Router, a *server.ProjectEffectiveSkillAPI) error {
	tags := []string{"project-skills"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "list-project-effective-skills", Method: http.MethodGet, Path: server.ProjectEffectiveSkillsPath,
			Summary:     "List the skills a project's sessions get",
			Description: "The project's effective skills (IMM-2878): its own, its organization's and the install's, the narrowest tier winning a name, one entry per name. A skill the project switched off is listed with switched_off true and is not launched. Needs ProjectSkills: Read in the project (every member); every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectSkillsRead,
		}, a.List),
		server.Register(router, server.Operation{
			OperationID: "get-project-effective-skill-bundle", Method: http.MethodGet, Path: server.ProjectEffectiveSkillBundlePath,
			Summary:     "Download the bundle of one of the skills a project's sessions get",
			Description: "The zip (application/zip, as an attachment, with X-Content-Type-Options: nosniff) of a skill in the project's effective set, whatever its tier: the project's own or one inherited from its organization or the install, so a member can read what the project's sessions get without the organization's or the install's own routes. 404 for a skill that is not in the set: another organization's, one the project switched off, one hidden by a nearer tier's skill of the same name, or an unknown id. Needs ProjectSkills: Read in the project; every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectSkillsRead,
		}, a.Bundle),
		server.Register(router, server.Operation{
			OperationID: "put-project-skill-override", Method: http.MethodPut, Path: server.ProjectSkillOverridePath,
			Summary:     "Switch an inherited skill off for a project",
			Description: "For a skill the project inherits from its organization or the install (a project's own skill is deleted instead: 404 here), and that is not hidden by a nearer tier's skill of the same name (404). Sessions launched or resumed from now on do not get it, and a running session keeps what it started with. Switching off the organization's skill does not bring back an install skill of the same name: the name stays unused. Idempotent. Needs ProjectSkills: Patch in the project (a Project Manager); every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectSkillsPatch,
		}, a.PutOverride),
		server.Register(router, server.Operation{
			OperationID: "delete-project-skill-override", Method: http.MethodDelete, Path: server.ProjectSkillOverridePath,
			Summary:     "Use an inherited skill in a project again",
			Description: "Removes the project's switch-off. Idempotent: 200 with the skill whether or not one was stored. 404 for a skill the project does not inherit. Needs ProjectSkills: Patch in the project; every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectSkillsPatch,
		}, a.DeleteOverride),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
