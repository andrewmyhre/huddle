package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The floor grant routes (IMM-2914, epic IMM-2913): the global Admin lets one
// project reach one namespace or Service of the hard floor, never the core.
// InstallEgressGrants is global, held by the Admin and by no organization
// role, project role or token, so an Organization Admin or a Project Manager
// can neither grant nor remove a grant, and the project's own egress routes
// refuse the floor and refuse to remove a grant. The routes sit under /admin,
// with the project in a {targetProjectID} segment, because the guard answers a
// {projectID} route only with a project-scoped permission.
var (
	installEgressGrantsRead   = server.Permission{Resource: server.InstallEgressGrants, Verb: server.Read}
	installEgressGrantsCreate = server.Permission{Resource: server.InstallEgressGrants, Verb: server.Create}
	installEgressGrantsDelete = server.Permission{Resource: server.InstallEgressGrants, Verb: server.Delete}
)

const egressGrantTokens = "; every token (project, organization and install) is refused."

// registerEgressGrants registers the floor grant routes.
func registerEgressGrants(router *server.Router, a *server.ProjectEgressAPI) error {
	tags := []string{"admin", "egress-grants"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "list-egress-floor", Method: http.MethodGet, Path: server.AdminEgressFloorPath,
			Summary:     "List the protected floor namespaces a project could be granted",
			Description: "Every live namespace in the hard floor (kube-system, kube-public, kube-node-lease, registry, woodpecker, argocd, longhorn-system, crossplane-system, pai, the old huddle namespaces and the rest), by name, with its Services and one row per Service port, each marked selectable or not with the reason, and a warning to show before a grant. The core is listed too, marked core and not grantable, with no Services: every namespace starting huddle-go (Huddle Go itself) or proj- (other projects' sessions), ingress-nginx (it reaches every Ingress), cilium-secrets and common-secrets. A namespace or Service labelled huddle-go/hidden=true is left out. 503 while discovery is off or still reading the cluster. Global Admin only (InstallEgressGrants: Read)" + egressGrantTokens,
			Tags:        tags, Permission: installEgressGrantsRead,
		}, a.FloorList),
		server.Register(router, server.Operation{
			OperationID: "list-admin-projects", Method: http.MethodGet, Path: server.AdminProjectsPath,
			Summary:     "List every project, for the Admin's project picker",
			Description: "Every project of every organization, with its id and name and its organization's id and name, by organization name then project name. Read-only and holds no secrets. It exists so a global Admin with no organization role can choose a project to manage its floor grants. Global Admin only (InstallEgressGrants: Read)" + egressGrantTokens,
			Tags:        tags, Permission: installEgressGrantsRead,
		}, a.ListProjects),
		server.Register(router, server.Operation{
			OperationID: "list-project-egress-grants", Method: http.MethodGet, Path: server.AdminProjectEgressGrantsPath,
			Summary:     "List a project's floor grants",
			Description: "The protected floor namespaces and Services the project has been granted, by namespace, Service and port; its ordinary allow-list entries are not here (GET /api/v1/projects/{projectID}/egress shows both, a grant with floor true). Global Admin only (InstallEgressGrants: Read)" + egressGrantTokens,
			Tags:        tags, Permission: installEgressGrantsRead,
		}, a.ListGrants),
		server.Register(router, server.Operation{
			OperationID: "create-project-egress-grant", Method: http.MethodPost, Path: server.AdminProjectEgressGrantsPath,
			Summary:     "Grant a project a protected floor namespace or Service",
			Description: "Puts a namespace (every pod on every port, one rule) or a Service (its selectable ports, or one) of the hard floor on the project's allow-list as a floor grant. It is built into each launch like any other namespace or Service rule, from the session's next launch on (a running session is updated at once, IMM-2771). A project that also holds the whole-network entry (kind cluster) already reaches the floor, so the grant adds nothing to its launches. 422, with the reason as the error's message, for a namespace in the core (code core: huddle-go*, proj-*, ingress-nginx, cilium-secrets, common-secrets, never grantable), a namespace outside the floor (code not_floor: add it to the project's own allow-list instead), a hidden, missing or unselectable target, malformed fields, or a 65th entry; 409 for a grant the project has; 503 while egress discovery is off or still reading the cluster. Writes an audit event in the project's audit (kind egress, action enable) and in the instance's (kind egress_grant, action create). Global Admin only (InstallEgressGrants: Create)" + egressGrantTokens,
			Tags:        tags, Permission: installEgressGrantsCreate, DefaultStatus: http.StatusCreated,
		}, a.AddGrant),
		server.Register(router, server.Operation{
			OperationID: "delete-project-egress-grant", Method: http.MethodDelete, Path: server.AdminProjectEgressGrantPath,
			Summary:     "Remove a floor grant from a project",
			Description: "Each session of the project stops having the rule: a running one has its NetworkPolicy updated at once, which cuts open connections (IMM-2771). Works whether or not egress discovery is on. 404 for a grant the project does not have, which includes its ordinary entries (those are removed by DELETE /api/v1/projects/{projectID}/egress/{entryID}, which refuses a grant with 403). Writes an audit event in the project's audit (kind egress, action disable) and in the instance's (kind egress_grant, action delete). Global Admin only (InstallEgressGrants: Delete)" + egressGrantTokens,
			Tags:        tags, Permission: installEgressGrantsDelete,
		}, a.DeleteGrant),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
