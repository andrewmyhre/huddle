// Package roles holds huddle-go's role graph and resource list as data, in
// the shape go-web-base core takes them: Roles is app.Options.Roles and
// Resources is app.Options.Resources (core/v0.4.0). It has no behaviour and
// no dependency on the rest of huddle-go, so db (the enforcer) and server
// (permission validation) both read it and neither owns it.
//
// docs/roles.md describes the same graph in prose, and TestRolesMatchDocs
// fails until the two agree. Core's RoleDef carries no scope, so the scope
// tag of each role (project, organization or global) and whether it is a
// project token's role are app data kept beside the graph (ScopeOf,
// IsTokenRole); db.CanGrant reads them.
//
// Eleven roles, none of them a global Manager (IMM-2254): Contributor,
// Secrets Manager, Project Manager, Workflow Manager, Organization Manager,
// Organization Admin, Provider Manager, Organization Owner, Admin (inherits
// nothing), and the token roles Agent Client and Project Agent Client.
package roles

import (
	coredb "github.com/andrewmyhre/go-web-base/core/db"
	"github.com/andrewmyhre/go-web-base/core/server"
)

// The role names.
const (
	Contributor     = "Contributor"
	SecretsManager  = "Secrets Manager"
	ProjectManager  = "Project Manager"
	WorkflowManager = "Workflow Manager"
	// Admin operates the instance and reads no content: it inherits nothing
	// (IMM-2254). It is core's own role name (coredb.AdminRole).
	Admin = coredb.AdminRole
	// The organization-scope roles (IMM-2183, IMM-2240).
	OrganizationManager = "Organization Manager"
	OrganizationAdmin   = "Organization Admin"
	ProviderManager     = "Provider Manager"
	OrganizationOwner   = "Organization Owner"
	// The roles a project token can hold (IMM-2149), never bound to a
	// user.
	AgentClient        = "Agent Client"
	ProjectAgentClient = "Project Agent Client"
	// The third token role (IMM-2457): copies files into a project.
	ProjectFilesWriter = "Project Files Writer"
)

// Scope is the widest kind of domain a role is meant for, the "(... scope)"
// of its heading in docs/roles.md. A role may be bound in its own scope or
// a wider one, never a narrower one.
type Scope int

// The scopes, narrowest first: the order is the comparison db.CanGrant makes.
const (
	ProjectScope Scope = iota
	OrganizationScope
	GlobalScope
)

// String is the docs' word for s.
func (s Scope) String() string {
	switch s {
	case ProjectScope:
		return "project"
	case OrganizationScope:
		return "organization"
	case GlobalScope:
		return "global"
	}
	return "unknown"
}

// scopes is each role's scope tag, keyed by role name.
var scopes = map[string]Scope{
	Contributor:         ProjectScope,
	SecretsManager:      ProjectScope,
	ProjectManager:      ProjectScope,
	WorkflowManager:     OrganizationScope, // re-scoped from global (IMM-2254)
	OrganizationManager: OrganizationScope,
	OrganizationAdmin:   OrganizationScope,
	ProviderManager:     OrganizationScope,
	OrganizationOwner:   OrganizationScope,
	Admin:               GlobalScope,
	AgentClient:         ProjectScope,
	ProjectAgentClient:  ProjectScope,
	ProjectFilesWriter:  ProjectScope,
}

// ScopeOf is the scope tag of the role called name, and false for a name
// that is not a role.
func ScopeOf(name string) (Scope, bool) {
	s, ok := scopes[name]
	return s, ok
}

// IsTokenRole reports whether name is a project token's role, which is
// never bound to a user.
func IsTokenRole(name string) bool {
	return name == AgentClient || name == ProjectAgentClient || name == ProjectFilesWriter
}

// Resources are the kinds of object a permission applies to, with the extra
// verbs that apply to one resource only. Every one has Read, Create, Patch
// and Delete. It is app.Options.Resources.
func Resources() []server.ResourceDef {
	return []server.ResourceDef{
		{Name: "Projects"},
		{Name: "AgentConversations", Verbs: []server.Verb{"ReadOwn"}},
		{Name: "AgentMessages", Verbs: []server.Verb{"ReadOwn", "CreateOwn"}},
		{Name: "PermissionPrompts", Verbs: []server.Verb{"Answer"}},
		// A project's always-allow rules (IMM-2417).
		{Name: "PermissionRules"},
		{Name: "Requests", Verbs: []server.Verb{"ReadOwn", "PatchOwn"}},
		{Name: "ProjectFiles"},
		{Name: "Workflows", Verbs: []server.Verb{"Run"}},
		{Name: "WorkflowSteps"},
		// The runs of a workflow in a project (IMM-3034): read by the
		// project roles that read its agents, never by the organization-scoped
		// Workflow Manager. Starting and cancelling a run is Workflows: Run.
		{Name: "WorkflowRuns"},
		{Name: "Secrets"},
		// A project's egress allow-list and the discovered targets its
		// picker offers (ADR 0002 D6, IMM-2462).
		{Name: "ProjectEgress"},
		{Name: "UserInvitation"},
		{Name: "WorkflowLink"},
		{Name: "Organizations"},
		{Name: "RoleBindings"},
		{Name: "Users"},
		{Name: "AccessReviews"},
		{Name: "Providers"},
		{Name: "HarnessLab", Verbs: []server.Verb{"Run"}},
		// The Admin's per-organization Activity counts, which carry no
		// content (IMM-2252).
		{Name: "ActivityCounts"},
		// The instance's harness image catalog (IMM-2482), and the images
		// of it each project allows, with its default.
		{Name: "HarnessImages"},
		{Name: "ProjectImages"},
		// The remote MCP servers a project's sessions may use (IMM-2673,
		// epic IMM-2672).
		{Name: "ProjectMCPServers"},
		// An organization's email backend and its test send (IMM-2753, epic
		// IMM-2752).
		{Name: "OrganizationEmail"},
		// The MCP servers an organization registers for all its projects, and
		// those the Admin registers for the installation (IMM-2742, epic
		// IMM-2724).
		{Name: "OrganizationMCPServers"},
		{Name: "InstallMCPServers"},
		// Skills at the three tiers (IMM-2877, epic IMM-2875): a project's,
		// an organization's and the installation's, like the MCP servers.
		{Name: "ProjectSkills"},
		{Name: "OrganizationSkills"},
		{Name: "InstallSkills"},
		// Named sub-agent profiles at the three tiers (IMM-2891, epic
		// IMM-2889), granted exactly as the skills are.
		{Name: "ProjectProfiles"},
		{Name: "OrganizationProfiles"},
		{Name: "InstallProfiles"},
		// Always-allow rules at the organization and install tiers
		// (IMM-2906, epic IMM-2903), above a project's own PermissionRules.
		{Name: "OrganizationPermissionRules"},
		{Name: "InstallPermissionRules"},
		// Integrations (IMM-2996, epic IMM-2989, ADR 0004): an organization's
		// installed integrations, and the project's links to what the
		// organization installed.
		{Name: "OrganizationIntegrations"},
		{Name: "ProjectIntegrations"},
		// The Admin's install-wide integration config (IMM-3040).
		{Name: "InstallIntegrations"},
		// The floor grants only the global Admin makes (IMM-2914, epic
		// IMM-2913).
		{Name: "InstallEgressGrants"},
		// The Admin's read-only directory of organizations, projects and
		// sessions with their people (IMM-2931, metadata only).
		{Name: "InstallDirectory"},
		// The providers the global Admin registers for the whole install
		// (IMM-2727, epic IMM-2724).
		{Name: "InstallProviders"},
		// The install tokens the global Admin mints, lists and revokes
		// (IMM-2840, epic IMM-2836).
		{Name: "InstallTokens"},
		// An organization's limits, set by the global Admin alone (IMM-2849):
		// today its project limit.
		{Name: "OrganizationLimits"},
	}
}

// Roles is the role graph: each role, the roles it inherits and the
// permissions it grants itself, as "Resource: Verb". A role's effective
// permissions are the union of its own and everything it inherits. It is
// app.Options.Roles; each call returns a fresh copy.
//
// Inheritance is a graph, not a ladder: Project Manager inherits Contributor
// and Secrets Manager, Organization Manager inherits Project Manager,
// Organization Admin inherits Organization Manager, and Organization Owner
// inherits Organization Admin, Provider Manager and Workflow Manager. Admin
// inherits nothing (IMM-2254).
func Roles() []coredb.RoleDef {
	return []coredb.RoleDef{
		{
			Name: Contributor,
			Permissions: []string{
				"Projects: Read",
				"AgentConversations: Read", "AgentConversations: Create",
				// Renaming a conversation (IMM-2610); the handler narrows it
				// to its starter and a manager.
				"AgentConversations: Patch",
				"AgentMessages: Read", "AgentMessages: Create", "AgentMessages: Patch",
				"PermissionPrompts: Answer",
				"PermissionRules: Read", "PermissionRules: Create",
				"Requests: Read", "Requests: Patch",
				"ProjectFiles: Read", "ProjectFiles: Create", "ProjectFiles: Patch", "ProjectFiles: Delete",
				"Workflows: Read", "Workflows: Run",
				"WorkflowRuns: Read",
				"WorkflowSteps: Read",
				// Every member sees what the project can reach (ADR 0002 D6).
				"ProjectEgress: Read",
				// Every member sees which images the project's
				// conversations may run, and the default (IMM-2482).
				"ProjectImages: Read",
				// Every member sees which MCP servers the project's sessions
				// use and whether each is connected (IMM-2673).
				"ProjectMCPServers: Read",
				// Every member sees the skills the project has (IMM-2877).
				"ProjectSkills: Read",
				// Every member sees the sub-agent profiles the project has
				// (IMM-2891).
				"ProjectProfiles: Read",
				// Every member sees which integrations the project has linked
				// (IMM-2996), as they see its egress.
				"ProjectIntegrations: Read",
			},
		},
		{
			Name:        SecretsManager,
			Permissions: []string{"Secrets: Create", "Secrets: Patch", "Secrets: Delete"},
		},
		{
			Name:     ProjectManager,
			Inherits: []string{Contributor, SecretsManager},
			Permissions: []string{
				"UserInvitation: Create", "UserInvitation: Patch", "UserInvitation: Delete",
				// Contributors add always-allow rules; deleting one is a
				// manager's call (IMM-2417).
				"PermissionRules: Delete",
				// Deleting a conversation removes its messages and events for
				// everyone in the project, so it is a manager's call too; a
				// Contributor can stop one (IMM-2449).
				"AgentConversations: Delete",
				// Which catalog images the project allows, and its default
				// (IMM-2482): a manager's call.
				"ProjectImages: Create", "ProjectImages: Patch", "ProjectImages: Delete",
				// Registering an MCP server, and connecting it, lets every
				// member's sessions act as the person who connected it
				// (IMM-2673): a manager's call.
				"ProjectMCPServers: Create", "ProjectMCPServers: Patch", "ProjectMCPServers: Delete",
				// A project's skills put instructions and scripts in front of
				// every member's sessions (IMM-2877): a manager's call.
				"ProjectSkills: Create", "ProjectSkills: Patch", "ProjectSkills: Delete",
				// A project's profiles choose the model and tools every
				// member's sub-agents run with (IMM-2891): a manager's call.
				"ProjectProfiles: Create", "ProjectProfiles: Patch", "ProjectProfiles: Delete",
				// Linking what the organization already installed to the
				// project (IMM-2996): a manager's call. It cannot widen
				// reach, because only what the organization's admin installed
				// can be linked; there is no Patch.
				"ProjectIntegrations: Create", "ProjectIntegrations: Delete",
			},
		},
		{
			Name: WorkflowManager,
			Permissions: []string{
				"Workflows: Read", "Workflows: Create", "Workflows: Patch", "Workflows: Delete",
				"WorkflowSteps: Read", "WorkflowSteps: Create", "WorkflowSteps: Patch", "WorkflowSteps: Delete",
				"WorkflowLink: Create", "WorkflowLink: Delete",
			},
		},
		{
			Name:     OrganizationManager,
			Inherits: []string{ProjectManager},
			Permissions: []string{
				"Projects: Create", "Projects: Patch", "Projects: Delete",
				// So whoever creates projects can choose their providers.
				"Providers: Read",
			},
		},
		{
			Name:     OrganizationAdmin,
			Inherits: []string{OrganizationManager},
			Permissions: []string{
				"Organizations: Read", "Organizations: Patch",
				"RoleBindings: Read", "RoleBindings: Create", "RoleBindings: Delete",
				// Only an Organization Admin (and so an Owner) edits a
				// project's egress allow-list and browses the cluster's
				// Services for it, not a Project Manager (ADR 0002 D6).
				"ProjectEgress: Create", "ProjectEgress: Delete",
				// The organization's email backend, its credentials and
				// its test send (IMM-2753): Admin and Owner only.
				"OrganizationEmail: Read", "OrganizationEmail: Patch",
				// The organization's MCP servers (IMM-2742): connecting one
				// makes every member's sessions act as the connecting
				// person, across every project of the organization, so it
				// is an Organization Admin's call and not a Project
				// Manager's.
				"OrganizationMCPServers: Read", "OrganizationMCPServers: Create",
				"OrganizationMCPServers: Patch", "OrganizationMCPServers: Delete",
				// The organization's skills reach every project of it
				// (IMM-2877), so they are an Organization Admin's call.
				"OrganizationSkills: Read", "OrganizationSkills: Create",
				"OrganizationSkills: Patch", "OrganizationSkills: Delete",
				// The organization's profiles reach every project of it
				// (IMM-2891), so they are an Organization Admin's call.
				"OrganizationProfiles: Read", "OrganizationProfiles: Create",
				"OrganizationProfiles: Patch", "OrganizationProfiles: Delete",
				// An organization's always-allow rules reach every project of
				// it (IMM-2906), so they are an Organization Admin's call.
				"OrganizationPermissionRules: Read", "OrganizationPermissionRules: Create",
				"OrganizationPermissionRules: Delete",
				// The organization's integrations hold its credentials and
				// reach every project of it (IMM-2996), so installing,
				// configuring and removing one is an Organization Admin's call.
				"OrganizationIntegrations: Read", "OrganizationIntegrations: Create",
				"OrganizationIntegrations: Patch", "OrganizationIntegrations: Delete",
			},
		},
		{
			// An organization's providers (and the HarnessLab: Run permission, now unused by any route since IMM-2560), and no
			// project (IMM-2240). Organization Admin does not inherit it.
			Name: ProviderManager,
			Permissions: []string{
				"Providers: Read", "Providers: Create", "Providers: Patch", "Providers: Delete",
				"HarnessLab: Run",
			},
		},
		{
			Name:        OrganizationOwner,
			Inherits:    []string{OrganizationAdmin, ProviderManager, WorkflowManager},
			Permissions: []string{"Organizations: Delete"},
		},
		{
			// The global Admin operates and does not read (IMM-2254).
			Name: Admin,
			Permissions: []string{
				"Organizations: Read", "Organizations: Delete",
				"RoleBindings: Read",
				"Users: Read", "Users: Delete",
				"AccessReviews: Create",
				// Per-organization Activity counts, no content (IMM-2252).
				"ActivityCounts: Read",
				// The instance's harness image catalog (IMM-2482): an
				// instance resource, not any project's content.
				"HarnessImages: Read", "HarnessImages: Create", "HarnessImages: Patch", "HarnessImages: Delete",
				// The installation's MCP servers (IMM-2742): an instance
				// resource. Connecting one makes every user's sessions act as
				// the connecting Admin's account on that host.
				"InstallMCPServers: Read", "InstallMCPServers: Create", "InstallMCPServers: Patch", "InstallMCPServers: Delete",
				// The installation's skills reach every project (IMM-2877).
				"InstallSkills: Read", "InstallSkills: Create", "InstallSkills: Patch", "InstallSkills: Delete",
				// The installation's profiles reach every project (IMM-2891).
				"InstallProfiles: Read", "InstallProfiles: Create", "InstallProfiles: Patch", "InstallProfiles: Delete",
				// The installation's always-allow rules reach every project
				// (IMM-2906).
				"InstallPermissionRules: Read", "InstallPermissionRules: Create", "InstallPermissionRules: Delete",
				// A project's reach into the hard floor is the Admin's alone
				// to grant (IMM-2914): no organization role holds it, so an
				// Organization Admin cannot widen its own projects' reach
				// into kube-system.
				"InstallEgressGrants: Read", "InstallEgressGrants: Create", "InstallEgressGrants: Delete",
				// The directory of every organization, project and session
				// and who is in each (IMM-2931): metadata only, read-only,
				// the Admin's alone. It reads no session content.
				"InstallDirectory: Read",
				// The install tier of an integration's config (IMM-3040):
				// the deployment's GitHub App keys, set from the UI. The
				// Admin's alone; the secrets are write-only.
				"InstallIntegrations: Read", "InstallIntegrations: Patch",
				// The install-wide providers (IMM-2727): instance
				// configuration with a write-only credential, so the Admin
				// still reads no organization's provider.
				"InstallProviders: Read", "InstallProviders: Create", "InstallProviders: Patch", "InstallProviders: Delete",
				// The install tokens (IMM-2840): operator reads for a
				// script, minted by the Admin only and always expiring.
				"InstallTokens: Read", "InstallTokens: Create", "InstallTokens: Patch", "InstallTokens: Delete",
				// How many projects an organization may hold (IMM-2849):
				// the Admin's call alone, so an organization cannot raise
				// its own.
				"OrganizationLimits: Patch",
			},
		},
		{
			// The default role of a project token: starts conversations and
			// reaches only the ones it started.
			Name: AgentClient,
			Permissions: []string{
				"AgentConversations: Create", "AgentConversations: ReadOwn",
				"AgentMessages: CreateOwn", "AgentMessages: ReadOwn",
				"Requests: ReadOwn", "Requests: PatchOwn",
			},
		},
		{
			// The wide token role: every conversation of the token's project.
			Name: ProjectAgentClient,
			Permissions: []string{
				"AgentConversations: Create", "AgentConversations: Read",
				"AgentMessages: Create", "AgentMessages: Read",
			},
		},
		{
			// The import token role (IMM-2457): what cmd/huddle-import
			// calls with a token and nothing else: ProjectFiles: Read
			// for the listing that settles a 409, Create for mkdir and
			// new files, Patch for -overwrite. No Projects: Read, which
			// also lists the project's secret names and audit (the tool
			// skips its project lookup under a token); no Delete, no
			// conversations, secrets, egress, tokens or settings.
			Name: ProjectFilesWriter,
			Permissions: []string{
				"ProjectFiles: Read", "ProjectFiles: Create", "ProjectFiles: Patch",
			},
		},
	}
}
