package server

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	coreserver "github.com/andrewmyhre/go-web-base/core/server"
	"github.com/andrewmyhre/huddle/db"
)

// A Permission is what a caller must hold to invoke a route: a verb on a
// resource, in the form docs/roles.md uses, e.g. "Projects: Read", or
// Public or Authenticated. It is core's Permission (go-web-base core
// v0.5.0): core validates it and refuses a route without one. The
// project and organization scopes are core's ScopeProject and
// ScopeOrganization, which only this package's Guard reads (see guard).
//
// A role permission is checked in the global domain unless it is made
// project-scoped with InProject: then it is checked in the domain of the
// project its route's {projectID} path parameter names. One made
// organization-scoped with InOrganization is checked in the domain of the
// organization its route's {orgID} names (IMM-2184).
type Permission = coreserver.Permission

// Verb is an action on a resource, and Resource a kind of object.
type (
	Verb     = coreserver.Verb
	Resource = coreserver.Resource
)

// ProjectIDParam is the path parameter a project-scoped route names its
// project with. Core cannot check that a scoped permission and the route's
// path agree; TestEveryRouteScopeMatchesItsPath does, for the whole API.
const ProjectIDParam = "projectID"

// OrganizationIDParam is the path parameter an organization-scoped route
// names its organization with.
const OrganizationIDParam = "orgID"

// InProject returns p checked in the project named by the route's
// {projectID} path parameter, instead of in the global domain.
// db.AuthorizeIn checks that project's domain, its organization's and the
// global one, so an organization or a global binding still applies. p must
// be a role permission.
func InProject(p Permission) Permission { return p.In(coreserver.ScopeProject) }

// InOrganization returns p checked in the organization named by the route's
// {orgID} path parameter (its id or slug), instead of in the global domain:
// db.AuthorizeIn checks that organization's domain and then the global one,
// so a global binding still applies. p must be a role permission. A project
// token never passes one: it is bound to a project.
func InOrganization(p Permission) Permission { return p.In(coreserver.ScopeOrganization) }

// IsProjectScoped reports whether p was made project-scoped with InProject.
func IsProjectScoped(p Permission) bool { return p.Scope == coreserver.ScopeProject }

// IsOrganizationScoped reports whether p was made organization-scoped with
// InOrganization.
func IsOrganizationScoped(p Permission) bool { return p.Scope == coreserver.ScopeOrganization }

// Public declares that a route needs no role, for example GET /health.
var Public = coreserver.Public

// Authenticated declares that a route needs a signed-in user but no role,
// for example GET /api/v1/me. A request without a session is refused with
// 401.
var Authenticated = coreserver.Authenticated

// tokenRoute says which tokens an Authenticated route lets in, and what a
// token of a permitted scope must hold on top.
type tokenRoute struct {
	// scopes are the token scopes the route admits; every other scope is
	// refused (403) before the handler runs.
	scopes []db.TokenScope
	// needs, when set, is a permission the token's own role or set must
	// grant (Token.Allows); it is not checked in a domain, because the
	// scope test already settled where the token applies.
	needs *Permission
}

// signedInOrTokenRoutes are the Authenticated routes a token may also call
// (IMM-2179, widened by IMM-2841), keyed "METHOD pattern". Core's Permission
// cannot carry the flag, so the guard reads it here. Every other
// Authenticated or global route still refuses a token (guard.checkToken).
//
//   - GET /api/v1/projects: a project token (its own project) or an
//     organization token (its organization's projects); never an install token.
//   - GET /api/v1/orgs: an organization token, which is shown its own
//     organization and no other; a project or install token is refused.
//   - GET /api/v1/activity: an organization token holding AgentConversations:
//     Read, which lists the live sessions of its organization's projects.
var signedInOrTokenRoutes = map[string]tokenRoute{
	"GET " + ProjectsPath:      {scopes: []db.TokenScope{db.TokenScopeProject, db.TokenScopeOrganization}},
	"GET " + OrganizationsPath: {scopes: []db.TokenScope{db.TokenScopeOrganization}},
	"GET " + ActivityPath:      {scopes: []db.TokenScope{db.TokenScopeOrganization}, needs: &Permission{Resource: AgentConversations, Verb: Read}},
}

// SignedInOrTokenRoutes lists, as "METHOD pattern", the Authenticated routes
// a project token may also call, for the test that checks every one is
// registered.
func SignedInOrTokenRoutes() []string {
	out := make([]string, 0, len(signedInOrTokenRoutes))
	for k := range signedInOrTokenRoutes {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Validation errors, core's.
var (
	ErrNoPermission    = coreserver.ErrNoPermission
	ErrUnknownResource = coreserver.ErrUnknownResource
	ErrUnknownVerb     = coreserver.ErrUnknownVerb
	ErrVerbNotAllowed  = coreserver.ErrVerbNotAllowed
	ErrNoAuth          = coreserver.ErrNoAuth
	ErrUncheckedRoute  = coreserver.ErrUncheckedRoute
)

// ErrProjectScope is returned by checkScopes for a route whose scoped
// permission and path parameters disagree.
var ErrProjectScope = errors.New("permission scope does not match the route's path")

// checkScopes reports whether a route's permission scope matches the path
// parameters its path names: an organization-scoped permission needs an
// {orgID}, a project-scoped one a {projectID}, and a route with either
// parameter must declare the matching scope, so a project route can never
// be checked in the global domain only. Core accepts any scope on any path.
func checkScopes(method, path string, p Permission) error {
	hasOrg := strings.Contains(path, "{"+OrganizationIDParam+"}")
	if IsOrganizationScoped(p) && !hasOrg {
		return errScope(method, path, "an organization-scoped "+p.String()+" needs a {"+OrganizationIDParam+"} path parameter")
	}
	if hasOrg && !IsOrganizationScoped(p) {
		return errScope(method, path, "a route with {"+OrganizationIDParam+"} must declare an organization-scoped permission (server.InOrganization), not "+p.String())
	}
	hasProject := strings.Contains(path, "{"+ProjectIDParam+"}")
	if IsProjectScoped(p) && !hasProject {
		return errScope(method, path, "a project-scoped "+p.String()+" needs a {"+ProjectIDParam+"} path parameter")
	}
	if hasProject && !IsProjectScoped(p) {
		return errScope(method, path, "a route with {"+ProjectIDParam+"} must declare a project-scoped permission (server.InProject), not "+p.String())
	}
	return nil
}

func errScope(method, path, why string) error {
	return fmt.Errorf("route %s %s: %w: %s", method, path, ErrProjectScope, why)
}

// Verbs, from docs/roles.md (their per-resource list is roles.Resources).
const (
	Read   Verb = "Read"
	Create Verb = "Create"
	Patch  Verb = "Patch"
	Delete Verb = "Delete"
	// Answer applies only to PermissionPrompts ("PermissionPrompts: Answer").
	Answer Verb = "Answer"
	// Run applies only to Workflows and HarnessLab ("Workflows: Run",
	// "HarnessLab: Run"): Contributor grants the first and Admin the second.
	Run Verb = "Run"
	// ReadOwn and CreateOwn (IMM-2149) are Read and Create limited to the
	// sessions the caller created. No route declares them: a route
	// declaring Read or Create falls back to them (ownVariant), and the
	// handler then limits the caller to its own sessions. ReadOwn
	// applies to AgentConversations and AgentMessages, CreateOwn to
	// AgentMessages.
	ReadOwn   Verb = "ReadOwn"
	CreateOwn Verb = "CreateOwn"
	// ReadOwn and PatchOwn also apply to Requests (IMM-2024): the requests
	// the caller sent, that is, the messages whose created_by is the
	// caller. PatchOwn is Patch limited the same way.
	PatchOwn Verb = "PatchOwn"
)

// ownVariants maps a permission to the Own verb the guard falls back to
// when the caller lacks it. A session is created by its creator, so
// AgentConversations Create has none.
var ownVariants = map[Permission]Verb{
	{Resource: AgentConversations, Verb: Read}: ReadOwn,
	{Resource: AgentMessages, Verb: Read}:      ReadOwn,
	{Resource: AgentMessages, Verb: Create}:    CreateOwn,
	// A request is owned by whoever sent its message (IMM-2024).
	{Resource: Requests, Verb: Read}:  ReadOwn,
	{Resource: Requests, Verb: Patch}: PatchOwn,
}

// ownVariant is the Own verb p falls back to, for a project-scoped
// permission that has one.
func ownVariant(p Permission) (Verb, bool) {
	if !IsProjectScoped(p) {
		return "", false
	}
	v, ok := ownVariants[Permission{Resource: p.Resource, Verb: p.Verb}]
	return v, ok
}

// Resources, one per resource Resources() in roles/roles.go names (the
// roles package holds the role graph, docs/roles.md describes it). The
// comment names the role that lists it first (by name, not line, so an edit
// to the graph does not leave it pointing elsewhere).
const (
	Projects           Resource = "Projects"           // Contributor
	AgentConversations Resource = "AgentConversations" // Contributor; Project Manager (Delete). A stored RBAC resource name: policies and tokens hold the string, so it is not renamed.
	AgentMessages      Resource = "AgentMessages"      // Contributor
	PermissionPrompts  Resource = "PermissionPrompts"  // Contributor
	PermissionRules    Resource = "PermissionRules"    // Contributor (Read, Create); Project Manager (Delete)
	Requests           Resource = "Requests"           // Contributor
	ProjectFiles       Resource = "ProjectFiles"       // Contributor
	Workflows          Resource = "Workflows"          // Contributor
	WorkflowSteps      Resource = "WorkflowSteps"      // Contributor
	WorkflowRuns       Resource = "WorkflowRuns"       // Contributor (Read), project scope (IMM-3034)
	Secrets            Resource = "Secrets"            // Secrets Manager
	// ProjectEgress is a project's egress allow-list and the discovery that
	// feeds its picker (ADR 0002 D6).
	ProjectEgress  Resource = "ProjectEgress"  // Contributor (Read); Organization Admin (Create, Delete)
	UserInvitation Resource = "UserInvitation" // Project Manager
	WorkflowLink   Resource = "WorkflowLink"   // Workflow Manager
	Organizations  Resource = "Organizations"  // Organization Admin
	// RoleBindingsResource is "RoleBindings"; RoleBindings is the sign-in
	// gate's interface (authz.go).
	RoleBindingsResource Resource = "RoleBindings"  // Organization Admin
	Users                Resource = "Users"         // Admin
	AccessReviews        Resource = "AccessReviews" // Admin
	Providers            Resource = "Providers"     // Admin
	HarnessLab           Resource = "HarnessLab"    // Admin
	// ActivityCounts is the Admin's per-organization Activity counts,
	// which carry no content (IMM-2252).
	ActivityCounts Resource = "ActivityCounts" // Admin
	// HarnessImages is the instance's harness image catalog (IMM-2482).
	HarnessImages Resource = "HarnessImages" // Admin
	// ProjectImages is the catalog images a project allows and its default
	// (IMM-2482).
	ProjectImages Resource = "ProjectImages" // Contributor (Read); Project Manager (Create, Patch, Delete)
	// ProjectMCPServers is the remote MCP servers a project registers and
	// connects (IMM-2673, epic IMM-2672).
	ProjectMCPServers Resource = "ProjectMCPServers" // Contributor (Read); Project Manager (Create, Patch, Delete)
	// OrganizationMCPServers and InstallMCPServers are the remote MCP servers
	// an organization registers for all its projects and the Admin registers
	// for the whole installation (IMM-2742, epic IMM-2724). Every project
	// member reads them through the project's effective list
	// (ProjectMCPServers: Read), so these resources hold the tier's own routes.
	OrganizationMCPServers Resource = "OrganizationMCPServers" // Organization Admin (Read, Create, Patch, Delete)
	InstallMCPServers      Resource = "InstallMCPServers"      // Admin (Read, Create, Patch, Delete)
	// ProjectSkills, OrganizationSkills and InstallSkills are the skills at
	// the three tiers (IMM-2877, epic IMM-2875), as the MCP servers' are. No
	// token can hold any of them: none is in a token allow-list.
	ProjectSkills      Resource = "ProjectSkills"      // Contributor (Read); Project Manager (Create, Patch, Delete)
	OrganizationSkills Resource = "OrganizationSkills" // Organization Admin (Read, Create, Patch, Delete)
	InstallSkills      Resource = "InstallSkills"      // Admin (Read, Create, Patch, Delete)
	// ProjectProfiles, OrganizationProfiles and InstallProfiles are the named
	// sub-agent profiles at the three tiers (IMM-2891, epic IMM-2889),
	// granted as the skills are. No token can hold any of them.
	ProjectProfiles      Resource = "ProjectProfiles"      // Contributor (Read); Project Manager (Create, Patch, Delete)
	OrganizationProfiles Resource = "OrganizationProfiles" // Organization Admin (Read, Create, Patch, Delete)
	InstallProfiles      Resource = "InstallProfiles"      // Admin (Read, Create, Patch, Delete)
	// OrganizationPermissionRules and InstallPermissionRules are the
	// always-allow rules an organization sets for all its projects and the
	// Admin sets for the whole installation (IMM-2906, epic IMM-2903), above
	// a project's own PermissionRules. Read, Create and Delete; a rule is never
	// edited. No token can hold either.
	OrganizationPermissionRules Resource = "OrganizationPermissionRules" // Organization Admin (Read, Create, Delete)
	InstallPermissionRules      Resource = "InstallPermissionRules"      // Admin (Read, Create, Delete)
	// InstallEgressGrants is the floor grants the global Admin alone makes
	// (IMM-2914, epic IMM-2913): letting one project reach one namespace or
	// Service of the hard floor (kube-system, the old huddle namespaces, ...),
	// never the core. Read, Create and Delete, held by the Admin and by no
	// organization role, project role or token; the handlers refuse a token
	// even where the guard would let one through.
	InstallEgressGrants Resource = "InstallEgressGrants" // Admin (Read, Create, Delete)
	// InstallDirectory is the Admin's read-only directory of organizations,
	// projects and sessions and the people in each (IMM-2931). Metadata only:
	// no transcript, message, event, file, prompt or secret. Read only, held
	// by the Admin and by no organization role, project role or token.
	InstallDirectory Resource = "InstallDirectory" // Admin (Read)
	// OrganizationIntegrations is what an organization installs and
	// configures, and ProjectIntegrations a project's links to it (IMM-2996,
	// epic IMM-2989, ADR 0004). No token can hold either.
	OrganizationIntegrations Resource = "OrganizationIntegrations" // Organization Admin (Read, Create, Patch, Delete)
	// InstallIntegrations is the install tier of an integration's config: the
	// global Admin sets each kind's deployment-wide values (the GitHub App's
	// id and keys) from the UI instead of the environment (IMM-3040). Read and
	// Patch, held by the Admin alone; no token can hold it.
	InstallIntegrations Resource = "InstallIntegrations" // Admin (Read, Patch)
	ProjectIntegrations Resource = "ProjectIntegrations" // Contributor (Read); Project Manager (Create, Delete)
	// OrganizationEmail is an organization's email backend and its test send
	// (IMM-2753, epic IMM-2752).
	OrganizationEmail Resource = "OrganizationEmail" // Organization Admin (Read, Patch)
	// InstallProviders is the providers the global Admin registers for the
	// whole install (IMM-2727, epic IMM-2724).
	InstallProviders Resource = "InstallProviders" // Admin
	// InstallTokens is the install tokens the global Admin manages: the API
	// tokens that reach the install-wide operator reads (IMM-2840, epic
	// IMM-2836). Only the Admin holds it, and no token can: it is not in the
	// install allow-list, so a token can never mint, list or revoke one.
	InstallTokens Resource = "InstallTokens" // Admin
	// OrganizationLimits is what bounds an organization, set by the global
	// Admin alone (IMM-2849): its project limit. Patch only is granted.
	OrganizationLimits Resource = "OrganizationLimits" // Admin (Patch)
)
