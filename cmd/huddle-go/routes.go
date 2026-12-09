package main

import (
	"errors"
	"net/http"
	"strings"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/egress"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/integrations/outbox"
	"github.com/andrewmyhre/huddle/mcpclient"
	"github.com/andrewmyhre/huddle/server"
	"github.com/andrewmyhre/huddle/settings"
)

// version is the API version reported in the OpenAPI document.
const version = "0.1.0"

// errSpecOnly is what the stand-in authorizer answers if anything ever calls
// it.
var errSpecOnly = errors.New("spec-only authorizer: not for serving")

// specOnlyAuthorizer stands in for the Casbin authorizer when the openapi
// command renders the document: it is never called.
type specOnlyAuthorizer struct{}

func (specOnlyAuthorizer) Authorize(string, db.Scope, string, string) (bool, error) {
	return false, errSpecOnly
}
func (specOnlyAuthorizer) HasRoleBinding(string) (bool, error) { return false, errSpecOnly }

// deps are the stores and services the routes and the Guard need. Each may
// be nil, and a route whose dependency is missing is not registered. They
// are built from core's app.Deps by wiring.build.
type deps struct {
	// backfill is the one-shot personal-organization backfill (IMM-2740),
	// started by runBackground once the server is serving. Nil without a
	// database.
	backfill *personalBackfill
	// integrationOutbox is the store the integration outbox's worker and
	// sweeper run on (IMM-2998). Nil without a database.
	integrationOutbox outbox.Store
	// policy is the enforcer whose in-memory policy runBackground keeps in
	// step with the stored one across API pods (IMM-2194). Nil without a
	// database.
	policy *db.Enforcer
	// sessions holds signed-in sessions; without it only /health (core's) is
	// served.
	sessions server.SessionStore
	// authorizer decides role permissions (Casbin over Postgres).
	authorizer server.Authorizer
	// roles lists a user's role bindings for /api/v1/me (Casbin over Postgres).
	roles server.RoleReader
	// tokens resolves project tokens (Postgres) and tokenRoles decides what
	// a token's role grants (Casbin). Without them a bearer token is
	// refused with 401.
	tokens     server.TokenStore
	tokenRoles server.RoleAuthorizer
	// slugs lets a project route name its project by slug (IMM-2179).
	slugs server.ProjectSlugs
	// projectOrgs reads a project's organization, so an organization
	// binding applies in its projects (IMM-2183).
	projectOrgs server.ProjectOrganizations
	// orgSlugs lets an organization route name its organization by slug
	// (IMM-2184).
	orgSlugs server.OrganizationSlugs
	// providers is the provider CRUD API (Postgres, credentials sealed
	// with the credentials key). Its routes need roles, so it is
	// registered only with a session store and an authorizer.
	providers *server.ProviderAPI
	// projects is the project CRUD API (Postgres). Like providers it is
	// registered only with a session store and an authorizer.
	projects *server.ProjectAPI
	// organizations is the organizations API (Postgres and Casbin,
	// IMM-2184). Registered like projects.
	organizations *server.OrganizationAPI
	// admin is the Admin's organization list (IMM-2255); nil leaves it out.
	admin *server.AdminAPI
	// invitations is the invitation routes under an organization
	// (IMM-2248); nil leaves them out.
	invitations *server.InvitationAPI
	// planner checks a session's harness, provider and model choice
	// (Postgres and the provider credentials). It serves no route.
	planner *server.HarnessPlanner
	// sessions is the project session API (Postgres, the
	// planner's provider checks and the hub). runBackground starts it once
	// the hub is up.
	sessionAPI *server.SessionAPI
	// projectTokens is the project token management API (Postgres,
	// IMM-2150). Registered like projects.
	projectTokens *server.ProjectTokenAPI
	// organizationTokens is the organization token management API
	// (IMM-2839); nil registers no route.
	organizationTokens *server.OrganizationTokenAPI
	// installTokens is the Admin's install token management (IMM-2840); nil
	// leaves it out.
	installTokens *server.InstallTokenAPI
	// personalTokens is the signed-in user's own personal API token
	// management (IMM-2871); nil leaves it out.
	personalTokens *server.PersonalTokenAPI
	// projectSecrets is the project secrets API (Postgres, values sealed
	// with the credentials key, IMM-2461). Registered like projects.
	projectSecrets *server.ProjectSecretAPI
	// projectMCP is the project MCP server registry (IMM-2673).
	projectMCP *server.ProjectMCPServerAPI
	// projectSkills is a project's effective skills and its switch-offs
	// (IMM-2878).
	projectSkills *server.ProjectEffectiveSkillAPI
	// projectMCPOAuth is the MCP servers' OAuth routes (IMM-2674); it serves
	// the organization and install tiers' sign-in routes too (IMM-2742).
	projectMCPOAuth *server.MCPOAuthAPI
	// tieredMCP is the organization and install MCP server registries (IMM-2742).
	tieredMCP *server.TieredMCPServerAPI
	// skills is the skills management API at the three tiers (IMM-2877).
	skills *server.SkillAPI
	// profiles is the named sub-agent profiles API at the three tiers and a
	// project's effective profiles (IMM-2891).
	profiles *server.ProfileAPI
	// workflows is an organization's workflows API (IMM-2028).
	workflows *server.WorkflowAPI
	// workflowSteps is a workflow's steps API (IMM-2029).
	workflowSteps *server.WorkflowStepAPI
	// workflowRuns is a project's runs of its organization's workflows (IMM-3034).
	workflowRuns *server.WorkflowRunAPI
	// workflowEngine executes them (IMM-3035); begun by hub.go with sessions.
	workflowEngine *server.WorkflowEngine
	// tierRules serves the organization and install always-allow rule routes and a project's switch-offs (IMM-2906).
	tierRules *server.TierPermissionRuleAPI
	// tierPermissionMode serves the organization and install default permission mode (IMM-2928).
	tierPermissionMode *server.TierPermissionModeAPI
	// projectHuddleMail is a project's Huddle Mail opt-in (IMM-2755).
	projectHuddleMail *server.ProjectHuddleMailAPI
	// projectBuiltinTools is a project's choice of a built-in server's tools (IMM-3001).
	projectBuiltinTools *server.ProjectBuiltinMCPToolsAPI
	// personalMCP is the signed-in user's own MCP servers (IMM-2746); its
	// OAuth routes are on projectMCPOAuth.
	personalMCP *server.PersonalMCPServerAPI
	// subscriptions is the signed-in user's own Claude subscription
	// credentials (IMM-2956).
	subscriptions *server.ClaudeSubscriptionAPI
	// claudeLogin is the Claude subscription login relay (IMM-2961); it
	// launches through the hub, so runBackground starts it.
	claudeLogin *server.ClaudeLoginAPI
	// mcpStore and mcpClient are the MCP proxy's store and remote client
	// (IMM-2675); the client is closed with the server.
	mcpStore  *server.MCPStore
	mcpClient *mcpclient.Client
	// egressDiscovery is the egress discovery route (IMM-2462); its source
	// is nil when HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY is off, and
	// the route then answers 503. Registered like projects.
	egressDiscovery *server.EgressDiscoveryAPI
	// discovery is the informers behind it, started by runBackground; nil
	// when discovery is off.
	discovery *egress.Discovery
	// projectInstructions is a project's agent instructions (IMM-2566).
	projectInstructions *server.ProjectInstructionAPI
	// organizationInstructions is an organization's agent instructions
	// (IMM-2567).
	organizationInstructions *server.OrganizationInstructionAPI
	// personalMCPSwitches is the allow_personal_mcp switches of organizations
	// and projects (IMM-2749).
	personalMCPSwitches *server.PersonalMCPSwitchAPI
	// organizationEmail is an organization's email backend (IMM-2753).
	organizationEmail *server.OrganizationEmailAPI
	// integrationEvents is the shared inbound webhook route (IMM-2997).
	integrationEvents *server.IntegrationEventsAPI
	// organizationIntegrations is an organization's installed integrations
	// (IMM-2995).
	organizationIntegrations *server.OrganizationIntegrationsAPI
	// githubInstall is the GitHub App install flow (IMM-2981).
	githubInstall *server.GitHubInstallAPI
	// installIntegrations is the install tier of an integration's config and
	// the GitHub App manifest flow (IMM-3040).
	installIntegrations *server.InstallIntegrationsAPI
	// projectIntegrations is a project's links to them (IMM-2999).
	projectIntegrations *server.ProjectIntegrationsAPI
	// userIntegrations is the signed-in user's own integration connections
	// (IMM-3002).
	userIntegrations *server.UserIntegrationsAPI
	// projectEgress is the project egress allow-list (IMM-2464).
	// Registered like projects.
	projectEgress *server.ProjectEgressAPI
	// projectKubeAccess names a project's Kubernetes API subject
	// (IMM-2763). Registered like projects.
	projectKubeAccess *server.ProjectKubeAccessAPI
	// images is the harness image catalog and each project's allowed
	// images (IMM-2482). Registered like projects.
	images *server.HarnessImageAPI
	// resourceCeiling is the install's ceiling on a profile's and a step's pod
	// resources (IMM-3094), the global Admin's like the catalog.
	resourceCeiling *server.ResourceCeilingAPI
	// userSettings is the signed-in user's own settings (Postgres,
	// IMM-2014). Registered like projects.
	userSettings *server.UserSettingsAPI
	// projectFiles is the project files read routes (IMM-2426); its broker
	// may be nil, which makes them answer 503.
	projectFiles *server.ProjectFilesAPI
	// users is the user directory (IMM-2202): names, and emails for an
	// admin in scope, for subjects. nil without a database.
	users *server.UserAPI
	// adminVolumeClasses lists the cluster's StorageClasses for the volumes
	// pickers (IMM-3146); nil while the volumes kind is not built.
	adminVolumeClasses *server.AdminVolumeClassesAPI
	// storage is the read-only view of a project's and a session's claims
	// (IMM-3153); nil while project volumes are off.
	storage *server.StorageAPI
	// adminUsers is the Admin's user list and block routes (IMM-2256).
	adminUsers *server.AdminUserAPI
	// directory is the Admin's read-only directory of organizations,
	// projects and sessions (IMM-2931).
	directory *server.DirectoryAPI
	// blocked is the guard's set of blocked users; nil refuses none.
	blocked *server.BlockedUsers
	// filesWrite is the project files write routes (IMM-2427); its broker
	// is nil when the files broker is not configured, and every route then
	// answers 503.
	filesWrite *server.FilesWriteAPI
	// log is where handlers log; nil logs nothing.
	log *zap.Logger
	// runtime is the harness runtime driver HUDDLE_RUNTIME_DRIVER selects.
	// Built and validated at startup; runBackground's hub launches through
	// it.
	runtime runtime.RuntimeDriver
}

// configureAccess tells the Guard and the bearer middleware what d holds,
// by chained builder calls. A combination that could not authorize what it
// accepts (tokens without roles) is refused later, by registerRoutes. It
// reads d's stores only; the session store is core's, set on its router by
// core.
func configureAccess(a *server.Access, d deps) {
	a.WithLog(d.log).WithAuth(d.authorizer).
		WithProjectSlugs(d.slugs).WithProjectOrganizations(d.projectOrgs).WithOrganizationSlugs(d.orgSlugs)
	if d.tokens != nil {
		a.WithTokens(d.tokens, d.tokenRoles)
	}
	if d.blocked != nil {
		a.WithBlocked(d.blocked)
	}
}

// registerRoutes registers every operation huddle-go serves on top of core's
// built-ins (health, sign-in, logout). Each must declare the permission a
// caller needs to invoke it, or server.Public; one without is refused, and
// the server does not start. /api/v1/me is Authenticated: any signed-in user
// may read their own account; core's own /me is skipped (SkipBuiltins)
// because this one's body has multiple_organizations.
func registerRoutes(router *server.Router, d deps) error {
	if d.sessions == nil {
		return nil
	}
	if err := router.Validate(); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "get-me",
		Method:      http.MethodGet,
		Path:        server.MePath,
		Summary:     "Return the signed-in user",
		Tags:        []string{"auth"},
		Permission:  server.Authenticated,
	}, server.NewMe(d.roles, d.orgSlugs, d.log)); err != nil {
		return err
	}
	for _, r := range []struct {
		on  bool
		reg func() error
	}{
		{d.providers != nil, func() error { return registerProviders(router, d.providers) }},
		{d.projects != nil, func() error { return registerProjects(router, d.projects) }},
		{d.projects != nil, func() error { return registerProjectLimit(router, d.projects) }},
		{d.admin != nil, func() error { return registerAdmin(router, d.admin) }},
		{d.invitations != nil, func() error { return registerInvitations(router, d.invitations) }},
		{d.organizations != nil, func() error { return registerOrganizations(router, d.organizations) }},
		{d.sessionAPI != nil, func() error { return registerSessions(router, d.sessionAPI, d.sessions) }},
		{d.projectTokens != nil, func() error { return registerProjectTokens(router, d.projectTokens) }},
		{d.organizationTokens != nil, func() error { return registerOrganizationTokens(router, d.organizationTokens) }},
		{d.installTokens != nil, func() error { return registerInstallTokens(router, d.installTokens) }},
		{d.personalTokens != nil, func() error { return registerPersonalTokens(router, d.personalTokens) }},
		{d.projectSecrets != nil, func() error { return registerProjectSecrets(router, d.projectSecrets) }},
		{d.projectMCP != nil, func() error { return registerProjectMCPServers(router, d.projectMCP) }},
		{d.projectSkills != nil, func() error { return registerProjectEffectiveSkills(router, d.projectSkills) }},
		{d.skills != nil, func() error { return registerSkills(router, d.skills) }},
		{d.profiles != nil, func() error { return registerProfiles(router, d.profiles) }},
		{d.profiles != nil, func() error { return registerProjectEffectiveProfiles(router, d.profiles) }},
		{d.workflows != nil, func() error { return registerWorkflows(router, d.workflows) }},
		{d.workflowSteps != nil, func() error { return registerWorkflowSteps(router, d.workflowSteps) }},
		{d.workflowRuns != nil, func() error { return registerWorkflowRuns(router, d.workflowRuns) }},
		{d.tierRules != nil, func() error { return registerTierPermissionRules(router, d.tierRules) }},
		{d.tierPermissionMode != nil, func() error { return registerTierPermissionMode(router, d.tierPermissionMode) }},
		{d.projectHuddleMail != nil, func() error { return registerProjectHuddleMail(router, d.projectHuddleMail) }},
		{d.projectBuiltinTools != nil, func() error { return registerProjectBuiltinTools(router, d.projectBuiltinTools) }},
		{d.projectMCPOAuth != nil, func() error { return registerMCPOAuth(router, d.projectMCPOAuth) }},
		{d.tieredMCP != nil, func() error { return registerTieredMCPServers(router, d.tieredMCP) }},
		{d.projectMCPOAuth != nil, func() error { return registerTieredMCPOAuth(router, d.projectMCPOAuth) }},
		{d.personalMCP != nil, func() error { return registerPersonalMCPServers(router, d.personalMCP) }},
		{d.claudeLogin != nil, func() error { return registerClaudeLogin(router, d.claudeLogin) }},
		{d.personalMCP != nil && d.projectMCPOAuth != nil, func() error { return registerPersonalMCPOAuth(router, d.projectMCPOAuth) }},
		{d.subscriptions != nil, func() error { return registerClaudeSubscriptions(router, d.subscriptions) }},
		{d.egressDiscovery != nil, func() error { return registerEgressDiscovery(router, d.egressDiscovery) }},
		{d.projectEgress != nil, func() error { return registerProjectEgress(router, d.projectEgress) }},
		{d.projectEgress != nil, func() error { return registerEgressGrants(router, d.projectEgress) }},
		{d.projectKubeAccess != nil, func() error { return registerProjectKubeAccess(router, d.projectKubeAccess) }},
		{d.projectInstructions != nil, func() error { return registerProjectInstructions(router, d.projectInstructions) }},
		{d.organizationInstructions != nil, func() error { return registerOrganizationInstructions(router, d.organizationInstructions) }},
		{d.personalMCPSwitches != nil, func() error { return registerPersonalMCPSwitches(router, d.personalMCPSwitches) }},
		{d.organizationEmail != nil, func() error { return registerOrganizationEmail(router, d.organizationEmail) }},
		{d.integrationEvents != nil, func() error { return registerIntegrationEvents(router, d.integrationEvents) }},
		{d.organizationIntegrations != nil, func() error { return registerOrganizationIntegrations(router, d.organizationIntegrations) }},
		{d.githubInstall != nil, func() error { return registerGitHubInstall(router, d.githubInstall) }},
		{d.installIntegrations != nil, func() error { return registerInstallIntegrations(router, d.installIntegrations) }},
		{d.projectIntegrations != nil, func() error { return registerProjectIntegrations(router, d.projectIntegrations) }},
		{d.storage != nil, func() error { return registerStorage(router, d.storage) }},
		{d.userIntegrations != nil, func() error { return registerUserIntegrations(router, d.userIntegrations) }},
		{d.images != nil, func() error { return registerHarnessImages(router, d.images) }},
		{d.resourceCeiling != nil, func() error { return registerResourceCeiling(router, d.resourceCeiling) }},
		{d.projectFiles != nil, func() error { return registerProjectFilesRead(router, d.projectFiles, d.sessions) }},
		{d.projectFiles != nil, func() error { return registerProjectFileLink(router, d.projectFiles) }},
		{d.projectFiles != nil, func() error { return registerProjectFileView(router, d.projectFiles) }},
		{d.users != nil, func() error { return registerUsers(router, d.users) }},
		{d.adminVolumeClasses != nil, func() error { return registerAdminVolumeClasses(router, d.adminVolumeClasses) }},
		{d.adminUsers != nil, func() error { return registerAdminUsers(router, d.adminUsers) }},
		{d.directory != nil, func() error { return registerDirectory(router, d.directory) }},
		{d.userSettings != nil, func() error { return registerUserSettings(router, d.userSettings) }},
		{d.filesWrite != nil, func() error { return registerFilesWrite(router, d.filesWrite) }},
	} {
		if !r.on {
			continue
		}
		if err := r.reg(); err != nil {
			return err
		}
	}
	return nil
}

// The permission each provider route needs. Only
// Provider Manager and Organization Owner hold them, in their organization
// (db/rbac.go).
var (
	providersRead   = server.Permission{Resource: server.Providers, Verb: server.Read}
	providersCreate = server.Permission{Resource: server.Providers, Verb: server.Create}
	providersPatch  = server.Permission{Resource: server.Providers, Verb: server.Patch}
	providersDelete = server.Permission{Resource: server.Providers, Verb: server.Delete}

	// The same four permissions on the organization's provider routes
	// (IMM-2242): held in the organization's domain, which a Provider
	// Manager and an Organization Owner hold there. The global Admin holds
	// none of them (IMM-2254).
	orgProvidersRead   = server.InOrganization(providersRead)
	orgProvidersCreate = server.InOrganization(providersCreate)
	orgProvidersPatch  = server.InOrganization(providersPatch)
	orgProvidersDelete = server.InOrganization(providersDelete)
)

// registerProviders registers the provider routes, all under an
// organization: the flat /api/v1/providers routes are gone (IMM-2245).
func registerProviders(router *server.Router, p *server.ProviderAPI) error {
	if err := registerOrganizationProviders(router, p); err != nil {
		return err
	}
	return registerInstallProviders(router, p)
}

// The permission each install-provider route needs (IMM-2727): global, the
// Admin's alone. A Provider Manager or Owner holds none of them: they
// manage only their own organization's providers.
var (
	installProvidersRead   = server.Permission{Resource: server.InstallProviders, Verb: server.Read}
	installProvidersCreate = server.Permission{Resource: server.InstallProviders, Verb: server.Create}
	installProvidersPatch  = server.Permission{Resource: server.InstallProviders, Verb: server.Patch}
	installProvidersDelete = server.Permission{Resource: server.InstallProviders, Verb: server.Delete}
)

// registerInstallProviders registers the install-wide provider routes,
// separate from /orgs/{orgID}: the install organization is 404 there.
func registerInstallProviders(router *server.Router, p *server.ProviderAPI) error {
	const note = " Global Admin only. A provider of an organization is 404 here. The credential is never returned, only whether one is set."
	tags := []string{"admin", "providers"}
	if err := server.Register(router, server.Operation{
		OperationID: "list-install-providers",
		Method:      http.MethodGet,
		Path:        server.AdminProvidersPath,
		Summary:     "List the install-wide model providers",
		Description: "Needs InstallProviders: Read, which an install token may hold (a project token and an organization token are refused)." + note,
		Tags:        tags,
		Permission:  installProvidersRead,
	}, p.InstallList); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "list-install-provider-models",
		Method:      http.MethodGet,
		Path:        server.AdminProviderModelsPath,
		Summary:     "List the models an install provider offers",
		Description: "Needs InstallProviders: Read, which an install token may hold (a project token and an organization token are refused). Proxied from the provider's /v1/models." + note,
		Tags:        tags,
		Permission:  installProvidersRead,
	}, p.InstallModels); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID:   "create-install-provider",
		Method:        http.MethodPost,
		Path:          server.AdminProvidersPath,
		Summary:       "Add a model provider for the whole install",
		Description:   "Needs InstallProviders: Create. One credential serves every user, so its usage is the operator's bill: set concurrency_limit, allowed_models and run_cap_seconds. Until the tier-aware address check lands (IMM-2732) a cloud install must not register a private address here. The first one creates the reserved install organization row." + note,
		Tags:          tags,
		Permission:    installProvidersCreate,
		DefaultStatus: http.StatusCreated,
	}, p.InstallCreate); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "get-install-provider-default",
		Method:      http.MethodGet,
		Path:        server.AdminProviderDefaultPath,
		Summary:     "Read the install-wide default provider and model",
		Description: "Needs InstallProviders: Read, which an install token may hold (a project token and an organization token are refused). The last tier a create without provider_id and model falls back to, after the project's own default. Both null is no default; a model with a null provider means the default provider was deleted." + note,
		Tags:        tags,
		Permission:  installProvidersRead,
	}, p.InstallGetDefault); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "set-install-provider-default",
		Method:      http.MethodPut,
		Path:        server.AdminProviderDefaultPath,
		Summary:     "Set the install-wide default provider and model",
		Description: "Needs InstallProviders: Patch. A pair: an install provider and a model it allows, or both null to clear it. An organization, and a project in it, may override it." + note,
		Tags:        tags,
		Permission:  installProvidersPatch,
	}, p.InstallSetDefault); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "patch-install-provider",
		Method:      http.MethodPatch,
		Path:        server.AdminProviderPath,
		Summary:     "Change an install-wide model provider",
		Description: "Needs InstallProviders: Patch. Fields left out are kept. A null credential clears it; an omitted one is kept, except that a base_url that differs from the stored one clears the stored credential unless the same request sends a new one." + note,
		Tags:        tags,
		Permission:  installProvidersPatch,
	}, p.InstallPatch); err != nil {
		return err
	}
	return server.Register(router, server.Operation{
		OperationID: "delete-install-provider",
		Method:      http.MethodDelete,
		Path:        server.AdminProviderPath,
		Summary:     "Remove an install-wide model provider",
		Description: "Needs InstallProviders: Delete. A project that used it loses it as a default (its model is kept, so a launch says the default was deleted). An organization default that names it is kept the same way: creates in that organization that rely on it are refused with 'the organization's default provider has been deleted' until its Provider Manager sets a new one, and they do not fall through to the install default." + note,
		Tags:        tags,
		Permission:  installProvidersDelete,
	}, p.InstallDelete)
}

// registerOrganizationProviders registers the provider routes under an
// organization (IMM-2242). A provider of another organization is 404.
func registerOrganizationProviders(router *server.Router, p *server.ProviderAPI) error {
	const note = " A provider of another organization is 404. The credential is never returned, only whether one is set."
	tags := []string{"providers", "organizations"}
	if err := server.Register(router, server.Operation{
		OperationID: "list-organization-providers",
		Method:      http.MethodGet,
		Path:        server.OrganizationProvidersPath,
		Summary:     "List an organization's model providers",
		Description: "Needs Providers: Read in the organization." + note,
		Tags:        tags,
		Permission:  orgProvidersRead,
	}, p.OrgList); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "list-organization-provider-models",
		Method:      http.MethodGet,
		Path:        server.OrganizationProviderModelsPath,
		Summary:     "List the models an organization's provider offers",
		Description: "Needs Providers: Read in the organization. Proxied from the provider's /v1/models." + note,
		Tags:        tags,
		Permission:  orgProvidersRead,
	}, p.OrgModels); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "list-organization-inherited-providers",
		Method:      http.MethodGet,
		Path:        server.OrganizationInheritedProvidersPath,
		Summary:     "List the install providers an organization inherits",
		Description: "Needs Providers: Read in the organization. The providers the Admin registered for the whole install, which every project may use and which the organization may name as its default (IMM-2731). Names, ids, allowed models and limits only: never a kind, base URL or credential.",
		Tags:        tags,
		Permission:  orgProvidersRead,
	}, p.OrgInherited); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "get-organization-provider-default",
		Method:      http.MethodGet,
		Path:        server.OrganizationProviderDefaultPath,
		Summary:     "Read an organization's default provider and model",
		Description: "Needs Providers: Read in the organization. The tier a create without provider_id and model falls back to when its project has no default, before the install's. Both null is no default; a model with a null provider means the default provider was deleted.",
		Tags:        tags,
		Permission:  orgProvidersRead,
	}, p.OrgGetDefault); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "set-organization-provider-default",
		Method:      http.MethodPut,
		Path:        server.OrganizationProviderDefaultPath,
		Summary:     "Set an organization's default provider and model",
		Description: "Needs Providers: Patch in the organization (a Provider Manager or an Owner). A pair: a provider of the organization or of the install and a model it allows, or both null to clear it. A provider of another organization is 422. A project may override it.",
		Tags:        tags,
		Permission:  orgProvidersPatch,
	}, p.OrgSetDefault); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID:   "create-organization-provider",
		Method:        http.MethodPost,
		Path:          server.OrganizationProvidersPath,
		Summary:       "Add a model provider to an organization",
		Description:   "Needs Providers: Create in the organization.",
		Tags:          tags,
		Permission:    orgProvidersCreate,
		DefaultStatus: http.StatusCreated,
	}, p.OrgCreate); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "patch-organization-provider",
		Method:      http.MethodPatch,
		Path:        server.OrganizationProviderPath,
		Summary:     "Change an organization's model provider",
		Description: "Needs Providers: Patch in the organization. Fields left out are kept. A null credential clears it; an omitted one is kept, except that a base_url that differs from the stored one clears the stored credential unless the same request sends a new one." + note,
		Tags:        tags,
		Permission:  orgProvidersPatch,
	}, p.OrgPatch); err != nil {
		return err
	}
	return server.Register(router, server.Operation{
		OperationID: "delete-organization-provider",
		Method:      http.MethodDelete,
		Path:        server.OrganizationProviderPath,
		Summary:     "Remove an organization's model provider",
		Description: "Needs Providers: Delete in the organization." + note,
		Tags:        tags,
		Permission:  orgProvidersDelete,
	}, p.OrgDelete)
}

// The permission each project route needs. Read, Patch and Delete are
// project-scoped: they are checked in the domain of the project the path
// names (and globally), so a binding in that project is enough. Create is
// global on /projects, which may name any organization, and
// organization-scoped on /orgs/{orgID}/projects (IMM-2184), so an
// Organization Manager creates in its own organization. The list route
// needs only a signed-in user and filters by Projects: Read itself.
var (
	projectsCreateOrg = server.InOrganization(server.Permission{Resource: server.Projects, Verb: server.Create})
	projectRead       = server.InProject(server.Permission{Resource: server.Projects, Verb: server.Read})
	projectPatch      = server.InProject(server.Permission{Resource: server.Projects, Verb: server.Patch})
	projectDelete     = server.InProject(server.Permission{Resource: server.Projects, Verb: server.Delete})
)

// registerProjects registers the project CRUD routes.
func registerProjects(router *server.Router, p *server.ProjectAPI) error {
	if err := server.Register(router, server.Operation{
		OperationID: "list-projects",
		Method:      http.MethodGet,
		Path:        server.ProjectsPath,
		Summary:     "List the projects the caller may read",
		Description: "Any signed-in user may call it; the result holds only the projects the caller has Projects: Read in, in the project's organization or in that project. A project token may call it too, and gets only its own project; an organization token gets its organization's projects, whatever the project roles. An install token is refused (403). organization keeps one organization's projects.",
		Tags:        []string{"projects"},
		Permission:  server.Authenticated, // a project token may call it too: server.signedInOrTokenRoutes
	}, p.List); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID:   "create-organization-project",
		Method:        http.MethodPost,
		Path:          server.OrganizationProjectsPath,
		Summary:       "Create a project in an organization",
		Description:   "Needs Projects: Create in the organization (an Organization Manager there). Sending allowed_providers at all, even null, also needs Providers: Read in the organization the project goes in (only a binding in the organization counts); omitted, it allows every provider. With project volumes on, the project's files and sessions claims are provisioned too; if that fails nothing is kept and the answer is 503. An organization at its project limit (50 unless the install Admin set another; GET .../project-limit) answers 409 for every creator, a person or a token, before anything is made; an organization over its limit keeps its projects and is refused until it is under. A caller without the permission gets 403 whether or not the organization exists. An organization token may call it for its own organization when its set holds Projects: Create (a Custom token: no preset role holds it); the project's created_by is then the token's actor, token:org:<organization id>:<name>, and the answer does not show it. It cannot send allowed_providers (no token holds Providers: Read, so 403). A project token, an install token and an organization token of another organization are refused (403), the same text whether or not the organization exists.",
		Tags:          []string{"projects", "organizations"},
		Permission:    projectsCreateOrg,
		DefaultStatus: http.StatusCreated,
	}, p.CreateInOrganization); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "get-project",
		Method:      http.MethodGet,
		Path:        server.ProjectPath,
		Summary:     "Read a project",
		Description: "A caller without Projects: Read in the project gets 403 whether or not it exists. A token that reaches it is not shown created_by.",
		Tags:        []string{"projects"},
		Permission:  projectRead,
	}, p.Get); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "patch-project",
		Method:      http.MethodPatch,
		Path:        server.ProjectPath,
		Summary:     "Change a project",
		Description: "Fields left out are kept. A null allowed_providers allows every provider. Sending allowed_providers at all, even null, also needs Providers: Read in the project's organization.",
		Tags:        []string{"projects"},
		Permission:  projectPatch,
	}, p.Patch); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "leave-project",
		Method:      http.MethodDelete,
		Path:        server.ProjectLeavePath,
		Summary:     "Leave a project",
		Description: "IMM-2764. Removes the caller's own role bindings made in this project, and nothing else: never an organization-level binding of theirs, a global one, or another person's. Works in a personal and a team organization. Needs Projects: Read in the project and a session; every token (project, organization and install) is refused (403). 204 on success; 404 when the caller holds no binding in the project itself (a person who reaches it through an organization role has nothing to leave here); the only Project Manager may leave too, since an organization role always still manages the project. Sessions the caller started stay.",
		Tags:        []string{"projects"},
		Permission:  projectRead,
	}, p.Leave); err != nil {
		return err
	}
	return server.Register(router, server.Operation{
		OperationID: "delete-project",
		Method:      http.MethodDelete,
		Path:        server.ProjectPath,
		Summary:     "Remove a project",
		Description: "Also removes every role binding made in the project. With project volumes on, its claims are removed first; if that fails the project is kept and the answer is 503, so the delete can be retried.",
		Tags:        []string{"projects"},
		Permission:  projectDelete,
	}, p.Delete)
}

// The permission each organization route needs (IMM-2184). Creating an
// organization needs only a signed-in user (IMM-2247); deleting one is
// global (Admin); everything else is organization-scoped, checked in the domain of the organization the path
// names and globally, so an Organization Admin manages its own. The list
// needs only a signed-in user and filters itself.
var (
	organizationRead   = server.InOrganization(server.Permission{Resource: server.Organizations, Verb: server.Read})
	organizationPatch  = server.InOrganization(server.Permission{Resource: server.Organizations, Verb: server.Patch})
	organizationDelete = server.InOrganization(server.Permission{Resource: server.Organizations, Verb: server.Delete})
	bindingsRead       = server.InOrganization(server.Permission{Resource: server.RoleBindingsResource, Verb: server.Read})
	bindingsCreate     = server.InOrganization(server.Permission{Resource: server.RoleBindingsResource, Verb: server.Create})
	bindingsDelete     = server.InOrganization(server.Permission{Resource: server.RoleBindingsResource, Verb: server.Delete})
)

// registerOrganizations registers the organization and role binding routes.
func registerOrganizations(router *server.Router, o *server.OrganizationAPI) error {
	ops := []struct {
		op      server.Operation
		handler func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "list-organizations", Method: http.MethodGet, Path: server.OrganizationsPath,
			Summary:     "List the organizations the caller is bound in",
			Description: "Any signed-in user may call it; the result holds the organizations the caller holds Projects: Read, Providers: Read or Organizations: Read in (the global Admin holds the last everywhere), in the organization or in one of its projects. An organization token gets only its own organization, without created_by. A project token and an install token are refused (403).",
			Permission:  server.Authenticated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, o.List) }},
		{server.Operation{
			OperationID: "create-organization", Method: http.MethodPost, Path: server.OrganizationsPath,
			Summary:     "Create an organization",
			Description: "Any signed-in user may call it, and becomes the organization's Owner, in the same transaction as the create. In invite-only mode the caller must also hold a role binding somewhere, else 403. The slug is unique across the instance and fixed; a duplicate is 409. Every token (project, organization and install) is refused.",
			Permission:  server.Authenticated, DefaultStatus: http.StatusCreated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, o.Create) }},
		{server.Operation{
			OperationID: "ensure-personal-organization", Method: http.MethodPost, Path: server.PersonalOrganizationPath,
			Summary:     "Get or create the caller's personal organization",
			Description: "Idempotent: the first call makes the caller's personal organization (named Personal, with a random slug), its Owner binding and its General project; every later call returns the same organization. In invite-only mode the caller must hold a role binding somewhere, else 403. Any signed-in user may call it; every token (project, organization and install) is refused.",
			Permission:  server.Authenticated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, o.EnsurePersonal) }},
		{server.Operation{
			OperationID: "get-organization", Method: http.MethodGet, Path: server.OrganizationPath,
			Summary:     "Read an organization",
			Description: "A caller without Organizations: Read in the organization gets 403 whether or not it exists.",
			Permission:  organizationRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, o.Get) }},
		{server.Operation{
			OperationID: "patch-organization", Method: http.MethodPatch, Path: server.OrganizationPath,
			Summary:     "Rename an organization",
			Description: "Only the name changes; the slug is fixed. Needs Organizations: Patch in the organization.",
			Permission:  organizationPatch,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, o.Patch) }},
		{server.Operation{
			OperationID: "delete-organization", Method: http.MethodDelete, Path: server.OrganizationPath,
			Summary:     "Remove an organization",
			Description: "Needs Organizations: Delete: an Owner in its organization, or the global Admin. Refused with 409 while the organization has a project, and with 409 for a personal organization unless the caller holds Organizations: Delete globally (the Admin); the default organization is deletable like any other. Removes every role binding made in the organization, its pending invitations, its providers (with their credentials) and its lab runs, in the same transaction. With cascade=true (the global Admin only, 403 for anyone else, an Owner included) every project is deleted first through the project delete path, so its volume claims and project bindings go as they do for a project delete; if one fails the answer is that failure and a retry finishes the job.",
			Permission:  organizationDelete,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, o.Delete) }},
		{server.Operation{
			OperationID: "list-organization-bindings", Method: http.MethodGet, Path: server.OrganizationBindingsPath,
			Summary:     "List the role bindings in an organization and its projects",
			Description: "Needs RoleBindings: Read in the organization. Global bindings are not listed.",
			Permission:  bindingsRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, o.ListBindings) }},
		{server.Operation{
			OperationID: "create-organization-binding", Method: http.MethodPost, Path: server.OrganizationBindingsPath,
			Summary:     "Bind a user to a role in an organization or one of its projects",
			Description: "Needs RoleBindings: Create where the binding is made and every permission the role grants there, so nobody grants more than they hold. The subject must be a user id: not a role name, a project token, a domain (global, org: and anything, or a uuid), or padded with whitespace. Answers 201, also when the binding already existed; 404 if the organization was deleted while binding (the binding is revoked).",
			Permission:  bindingsCreate, DefaultStatus: http.StatusCreated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, o.Bind) }},
		{server.Operation{
			OperationID: "delete-organization-binding", Method: http.MethodDelete, Path: server.OrganizationBindingsPath,
			Summary:     "Remove a role binding from an organization or one of its projects",
			Description: "Needs RoleBindings: Delete where the binding is, and CanGrant on the role there (nobody removes a role they could not grant). Removes only a binding in the organization or one of its projects, never a global one. 404 when there is no such binding there. 409 for the organization's last Organization Owner binding, whoever the caller is.",
			Permission:  bindingsDelete,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, o.Unbind) }},
	}
	for _, x := range ops {
		x.op.Tags = []string{"organizations"}
		if err := x.handler(router, x.op); err != nil {
			return err
		}
	}
	return nil
}

// adminOrganizationsRead is what the Admin's organization list needs,
// checked globally (no InOrganization), so only the global Admin passes: an
// Organization Admin holds Organizations: Read in its own organization only.
var adminOrganizationsRead = server.Permission{Resource: server.Organizations, Verb: server.Read}

// registerAdmin registers the Admin's routes (IMM-2255).
func registerAdmin(router *server.Router, a *server.AdminAPI) error {
	return server.Register(router, server.Operation{
		OperationID: "list-admin-organizations", Method: http.MethodGet, Path: server.AdminOrganizationsPath,
		Summary:     "List every organization with counts",
		Description: "The Admin's operator view: every organization on the instance, with its slug, name, creator and how many projects, providers and members it has. Counts and metadata only: no project, provider, session or file content. Needs Organizations: Read globally (the Admin); an Organization Admin or Owner holds it in its own organization only, so gets 403. An install token holding Organizations: Read may call it; a project token and an organization token are refused.",
		Tags:        []string{"admin"},
		Permission:  adminOrganizationsRead,
	}, a.ListOrganizations)
}

// registerStorage registers the storage view routes (IMM-3153).
func registerStorage(router *server.Router, a *server.StorageAPI) error {
	if err := server.Register(router, server.Operation{
		OperationID: "get-project-storage", Method: http.MethodGet, Path: server.ProjectStoragePath,
		Summary:     "List a project's volumes with class, size, phase, node pin and mounting pods",
		Description: "Read-only, from the cluster at request time: the project's files and sessions claims and its extra volumes, each with its storage class, access modes, requested size, phase (Pending, Bound or Lost), the node its volume is pinned to (from the bound volume's node affinity; empty when it is not node-local, and node_pin_known is false when the API cannot read the volume) and the pods that mount it. differs_from_settings is absent until the migration work fills it. 502 when the cluster cannot be asked. Needs ProjectIntegrations: Read in the project (every member).",
		Tags:        []string{"projects", "integrations"},
		Permission:  projectIntegrationsRead,
	}, a.Project); err != nil {
		return err
	}
	return server.Register(router, server.Operation{
		OperationID: "get-session-storage", Method: http.MethodGet, Path: server.SessionStoragePath,
		Summary:     "List the volumes a session uses",
		Description: "Read-only, like the project's storage: the session's repository claim first, then the project's files, sessions and extra volume claims, each with class, access modes, size, phase, node pin and mounting pods. A session of another project answers 404. Needs Conversations: Read in the project, as reading the session does.",
		Tags:        []string{"sessions"},
		Permission:  sessionsRead,
	}, a.Session)
}

// registerAdminVolumeClasses registers the cluster StorageClass list (IMM-3146).
func registerAdminVolumeClasses(router *server.Router, a *server.AdminVolumeClassesAPI) error {
	return server.Register(router, server.Operation{
		OperationID: "list-admin-volume-storage-classes", Method: http.MethodGet, Path: server.AdminVolumeStorageClassesPath,
		Summary:     "List the cluster's storage classes and which the platform admits for volumes",
		Description: "Global Admin only (Organizations: Read, checked globally). Every StorageClass the cluster has, with its provisioner, reclaim policy, binding mode and whether it is the default, and admitted: whether the platform's admission policy accepts a sessions, repository workspace or project volume claim of that class (the admittedStorageClasses value of the huddle-platform chart). A class that is not admitted carries a reason, and a volumes config naming it is refused at save. 502 when the cluster cannot be asked. Where the platform does not publish its list (an older platform) only longhorn is taken as admitted, and the reason says so.",
		Tags:        []string{"admin", "integrations"},
		Permission:  adminOrganizationsRead,
	}, a.List)
}

// adminOrganizationLimitsPatch is what setting an organization's project
// limit needs, checked globally like adminOrganizationsRead. Only the global
// Admin holds OrganizationLimits (IMM-2849); an Organization Owner holds
// Organizations: Patch in its own organization, so that permission would let
// an organization raise its own limit.
var adminOrganizationLimitsPatch = server.Permission{Resource: server.OrganizationLimits, Verb: server.Patch}

// registerProjectLimit registers the organization project limit routes
// (IMM-2849).
func registerProjectLimit(router *server.Router, p *server.ProjectAPI) error {
	if err := server.Register(router, server.Operation{
		OperationID: "get-organization-project-limit", Method: http.MethodGet, Path: server.OrganizationProjectLimitPath,
		Summary:     "Read how many projects an organization has and may have",
		Description: "Needs Organizations: Read in the organization. The count is every project in it, whether or not the caller can read them; the limit is the Admin's override or the install default of 50. A project create at or over the limit is 409.",
		Tags:        []string{"organizations"},
		Permission:  organizationRead,
	}, p.GetProjectLimit); err != nil {
		return err
	}
	return server.Register(router, server.Operation{
		OperationID: "set-organization-project-limit", Method: http.MethodPut, Path: server.AdminOrganizationProjectLimitPath,
		Summary:     "Set an organization's project limit",
		Description: "The install Admin only: it needs OrganizationLimits: Patch, which only the Admin holds (an Organization Owner holds Organizations: Patch in its own organization, which is not enough), and a token is refused. A number from 0 to 100000 sets the limit (0 refuses every create); null goes back to the install default of 50. Lowering it below the organization's count deletes nothing: creates are refused until it is under the limit again.",
		Tags:        []string{"admin"},
		Permission:  adminOrganizationLimitsPatch,
	}, p.SetProjectLimit)
}

// registerInvitations registers the invitation routes (IMM-2248). They need
// the same permissions as the matching binding routes, and each handler
// asks CanGrant on the role as well.
func registerInvitations(router *server.Router, a *server.InvitationAPI) error {
	ops := []struct {
		op      server.Operation
		handler func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "list-organization-invitations", Method: http.MethodGet, Path: server.OrganizationInvitationsPath,
			Summary:     "List an organization's pending invitations",
			Description: "Needs RoleBindings: Read in the organization. Lists the invited emails, the organization's and its projects', unexpired only.",
			Permission:  bindingsRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.List) }},
		{server.Operation{
			OperationID: "create-organization-invitation", Method: http.MethodPost, Path: server.OrganizationInvitationsPath,
			Summary:     "Invite an email to a role in an organization or one of its projects",
			Description: "Needs RoleBindings: Create where the role is for and every permission the role grants there, as a binding does. The invitee is emailed once through Amazon SES (IMM-2690): who invited them, to what, the role and the sign-in link, and a note to sign in with Google using this address. The email holds no token. A failed send does not fail the invitation: it is created, with email_status failed, and can be resent. With no mail sender configured the status is not_configured. The invitation becomes a binding when a Google account whose email is verified and matches (without regard to case) signs in, if the inviter can still grant the role then; it is then deleted. It expires after 14 days. 409 when the same email already has a pending invitation to that role in that place.",
			Permission:  bindingsCreate, DefaultStatus: http.StatusCreated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Create) }},
		{server.Operation{
			OperationID: "resend-organization-invitation", Method: http.MethodPost, Path: server.OrganizationInvitationResendPath,
			Summary:     "Send an invitation's email again",
			Description: "Needs RoleBindings: Create in the organization and CanGrant on the invitation's role there, as creating it did. Returns the invitation with the new email_status. 429 when the invitation's email was attempted less than a minute ago; 404 for an invitation of another organization or an expired one; with no mail sender configured nothing is sent and the status is not_configured.",
			Permission:  bindingsCreate,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Resend) }},
		{server.Operation{
			OperationID: "delete-organization-invitation", Method: http.MethodDelete, Path: server.OrganizationInvitationPath,
			Summary:     "Revoke an invitation",
			Description: "Needs RoleBindings: Delete in the organization and CanGrant on the invitation's role there, like removing a binding. 404 when the organization has no such invitation.",
			Permission:  bindingsDelete,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Delete) }},
	}
	for _, x := range ops {
		x.op.Tags = []string{"organizations"}
		if err := x.handler(router, x.op); err != nil {
			return err
		}
	}
	return nil
}

// projectTokensManage is the permission every project token management
// route needs (IMM-2150): the project settings permission, Projects: Patch
// in the project, which an Organization Manager, Admin or Owner of its
// organization holds and neither token role does (nor the global Admin
// alone, IMM-2254), so a token cannot mint, list or revoke
// tokens. Listing needs it too: the list shows who holds which credential.
var projectTokensManage = projectPatch

// registerProjectTokens registers the project token management routes.
func registerProjectTokens(router *server.Router, a *server.ProjectTokenAPI) error {
	if err := server.Register(router, server.Operation{
		OperationID: "list-project-tokens",
		Method:      http.MethodGet,
		Path:        server.ProjectTokensPath,
		Summary:     "List a project's tokens",
		Description: "Newest first, revoked and expired ones included. Never returns a secret or its hash. Needs Projects: Patch in the project; every token (project, organization and install) is refused.",
		Tags:        []string{"project-tokens"},
		Permission:  projectTokensManage,
	}, a.List); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID:   "create-project-token",
		Method:        http.MethodPost,
		Path:          server.ProjectTokensPath,
		Summary:       "Create a project token",
		Description:   "Answers 201 with the token and its secret, the only time the secret is shown. Role defaults to Agent Client. expires_at is optional. A name the project already has (revoked tokens included) is 409. Needs Projects: Patch in the project; every token (project, organization and install) is refused.",
		Tags:          []string{"project-tokens"},
		Permission:    projectTokensManage,
		DefaultStatus: http.StatusCreated,
	}, a.Create); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "revoke-project-token",
		Method:      http.MethodDelete,
		Path:        server.ProjectTokenPath,
		Summary:     "Revoke a project token",
		Description: "Sets revoked_at and answers 204; the token is refused from then on. Idempotent: a revoked token answers 204 again and keeps its first revoked_at. A token the project does not have is 404. Needs Projects: Patch in the project; every token (project, organization and install) is refused.",
		Tags:        []string{"project-tokens"},
		Permission:  projectTokensManage,
	}, a.Revoke); err != nil {
		return err
	}
	return server.Register(router, server.Operation{
		OperationID:   "rotate-project-token",
		Method:        http.MethodPost,
		Path:          server.ProjectTokenRotatePath,
		Summary:       "Rotate a project token",
		Description:   rotateDescription("project") + " Needs Projects: Patch in the project; every token (project, organization and install) is refused.",
		Tags:          []string{"project-tokens"},
		Permission:    projectTokensManage,
		DefaultStatus: http.StatusCreated,
	}, a.Rotate)
}

// rotateDescription is the shared text of the three rotate routes (IMM-2842).
func rotateDescription(scope string) string {
	return "Mints a replacement with the same " + scope + ", role and permissions, named <name>-2 (or the first free <name>-N), and answers 201 with it and its secret, the only time the secret is shown. The replacement expires after the same lifetime the old token had, or never if the old one never expired. The old token keeps working until its expires_at becomes the earlier of now plus 24 hours and its own expiry (a rotation never extends an expiry), then it is refused like any expired token. A token is rotated once: a revoked token, or one already rotated, is 409 (rotate its replacement). A token that does not belong here is 404. Each rotation grants a fresh lifetime. Revoking the rotated token later ends only that token: its replacement stays live. Writes an audit row (action rotate) naming the old token and its role."
}

// organizationTokensManage is the permission every organization token
// management route needs (IMM-2839, decision 5 of IMM-2836): Organizations:
// Patch in the organization, which an Organization Admin or Owner holds and
// neither token role, no grantable custom permission, nor the global Admin
// alone (IMM-2254) does, so a token cannot mint, list or revoke tokens.
// Listing needs it too: the list shows who holds which credential.
var organizationTokensManage = organizationPatch

// registerOrganizationTokens registers the organization token management
// routes.
func registerOrganizationTokens(router *server.Router, a *server.OrganizationTokenAPI) error {
	if err := server.Register(router, server.Operation{
		OperationID: "list-organization-tokens",
		Method:      http.MethodGet,
		Path:        server.OrganizationTokensPath,
		Summary:     "List an organization's tokens",
		Description: "The organization's own tokens, newest first, revoked and expired ones included. Never returns a secret or its hash. Needs Organizations: Patch in the organization; every token (project, organization and install) is refused.",
		Tags:        []string{"organization-tokens"},
		Permission:  organizationTokensManage,
	}, a.List); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID:   "create-organization-token",
		Method:        http.MethodPost,
		Path:          server.OrganizationTokensPath,
		Summary:       "Create an organization token",
		Description:   "Answers 201 with the token and its secret, the only time the secret is shown. The token reaches every project of the organization. Role defaults to Agent Client; only a custom token may hold Projects: Create. expires_at is optional (the Tokens tab proposes 90 days). A name the organization already has (revoked tokens included) is 409. Needs Organizations: Patch in the organization; every token (project, organization and install) is refused. Writes an audit row naming the token and its role.",
		Tags:          []string{"organization-tokens"},
		Permission:    organizationTokensManage,
		DefaultStatus: http.StatusCreated,
	}, a.Create); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "revoke-organization-token",
		Method:      http.MethodDelete,
		Path:        server.OrganizationTokenPath,
		Summary:     "Revoke an organization token",
		Description: "Sets revoked_at and answers 204; the token is refused from then on. Idempotent: a revoked token answers 204 again and keeps its first revoked_at. A token the organization does not have is 404. Needs Organizations: Patch in the organization; every token (project, organization and install) is refused. Writes an audit row naming the token and its role.",
		Tags:        []string{"organization-tokens"},
		Permission:  organizationTokensManage,
	}, a.Revoke); err != nil {
		return err
	}
	return server.Register(router, server.Operation{
		OperationID:   "rotate-organization-token",
		Method:        http.MethodPost,
		Path:          server.OrganizationTokenRotatePath,
		Summary:       "Rotate an organization token",
		Description:   rotateDescription("organization") + " Needs Organizations: Patch in the organization; every token (project, organization and install) is refused.",
		Tags:          []string{"organization-tokens"},
		Permission:    organizationTokensManage,
		DefaultStatus: http.StatusCreated,
	}, a.Rotate)
}

// The install token management permissions (IMM-2840), checked globally (no
// InOrganization or InProject), so only the global Admin passes: an
// Organization Owner holds none of them in any domain these routes ask, and
// no token role or custom set can hold them.
var (
	installTokensRead   = server.Permission{Resource: server.InstallTokens, Verb: server.Read}
	installTokensCreate = server.Permission{Resource: server.InstallTokens, Verb: server.Create}
	installTokensDelete = server.Permission{Resource: server.InstallTokens, Verb: server.Delete}
)

// registerPersonalTokens registers the personal token management routes
// (IMM-2871): Authenticated, so any signed-in user manages their own, and a
// project, organization, install or personal token manages none.
func registerPersonalTokens(router *server.Router, a *server.PersonalTokenAPI) error {
	const own = " Any signed-in user, for their own tokens only (another user's id is 404); every token, a personal one included, is refused."
	for _, x := range []struct {
		op server.Operation
		h  func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "list-personal-tokens", Method: http.MethodGet, Path: server.MeTokensPath,
			Summary:     "List your personal API tokens",
			Description: "Newest first, revoked and expired ones included. Never returns a secret or its hash." + own,
			Permission:  server.Authenticated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.List) }},
		{server.Operation{
			OperationID: "create-personal-token", Method: http.MethodPost, Path: server.MeTokensPath,
			Summary:     "Create a personal API token",
			Description: "A personal token acts as you: it reaches what you can see in every organization and project (the personal organization's General project included) and loses access when you lose it. scopes chooses what it may do: read_sessions (the session and activity lists, sessions, events, messages, attachments and the files a session shows) send_messages (post a message or prompt to a session), manage_workflows (an organization's workflows, steps, links and inputs) and run_workflows (a project's workflow list and runs: start, cancel, list, read). It never reaches an admin route, token management or your settings. expires_at defaults to 30 days from now, must be in the future and at most 365 days away (422 otherwise). Answers 201 with the token and its secret, the only time the secret is shown. A name you already have (revoked tokens included) is 409. Send it as `Authorization: Bearer <secret>`. Every use is logged under you with the token's name." + own,
			Permission:  server.Authenticated, DefaultStatus: http.StatusCreated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Create) }},
		{server.Operation{
			OperationID: "revoke-personal-token", Method: http.MethodDelete, Path: server.MeTokenPath,
			Summary:     "Revoke a personal API token",
			Description: "Sets revoked_at and answers 204; the token is refused from then on. Idempotent: a revoked token answers 204 again and keeps its first revoked_at. A token that is not yours is 404." + own,
			Permission:  server.Authenticated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Revoke) }},
		{server.Operation{
			OperationID: "rotate-personal-token", Method: http.MethodPost, Path: server.MeTokenRotatePath,
			Summary:     "Rotate a personal API token",
			Description: rotateDescription("scopes") + " The replacement's expiry stays within 365 days. The rotation is not audited in a table: it is logged under you." + own,
			Permission:  server.Authenticated, DefaultStatus: http.StatusCreated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Rotate) }},
	} {
		x.op.Tags = []string{"auth", "personal-tokens"}
		if err := x.h(router, x.op); err != nil {
			return err
		}
	}
	return nil
}

// registerInstallTokens registers the install token management routes.
func registerInstallTokens(router *server.Router, a *server.InstallTokenAPI) error {
	for _, x := range []struct {
		op server.Operation
		h  func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "list-install-tokens", Method: http.MethodGet, Path: server.AdminTokensPath,
			Summary:     "List the install tokens",
			Description: "Newest first, revoked and expired ones included. Never returns a secret or its hash. Needs InstallTokens: Read globally (the Admin); an Organization Admin or Owner gets 403 and any token is refused.",
			Permission:  installTokensRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.List) }},
		{server.Operation{
			OperationID: "create-install-token", Method: http.MethodPost, Path: server.AdminTokensPath,
			Summary:     "Create an install token",
			Description: "An install token reaches the install-wide operator reads and nothing else: permissions is a chosen set from Organizations, ActivityCounts, Users, InstallProviders, InstallMCPServers and HarnessImages Read, never a role, and never any session or file content. Each must be one the caller holds (403 otherwise). expires_at is required, in the future and at most 365 days away (422 otherwise). Answers 201 with the token and its secret, the only time the secret is shown. A name the install already has (revoked tokens included) is 409. Needs InstallTokens: Create globally (the Admin); any token is refused.",
			Permission:  installTokensCreate, DefaultStatus: http.StatusCreated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Create) }},
		{server.Operation{
			OperationID: "revoke-install-token", Method: http.MethodDelete, Path: server.AdminTokenPath,
			Summary:     "Revoke an install token",
			Description: "Sets revoked_at and answers 204; the token is refused from then on. Idempotent: a revoked token answers 204 again and keeps its first revoked_at. A token that is not an install token is 404. Needs InstallTokens: Delete globally (the Admin); any token is refused.",
			Permission:  installTokensDelete,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Revoke) }},
		{server.Operation{
			OperationID: "rotate-install-token", Method: http.MethodPost, Path: server.AdminTokenRotatePath,
			Summary:     "Rotate an install token",
			Description: rotateDescription("scope") + " The replacement's expiry stays within 365 days. Rotating mints one token and ends another, so it needs InstallTokens: Create and InstallTokens: Delete globally (the Admin); any token is refused.",
			Permission:  installTokensCreate, DefaultStatus: http.StatusCreated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Rotate) }},
	} {
		x.op.Tags = []string{"admin", "install-tokens"}
		if err := x.h(router, x.op); err != nil {
			return err
		}
	}
	return nil
}

// The project secrets permissions (IMM-2461, ADR 0002 D6). Names and the
// audit list are readable by every project member (Projects: Read), so a
// Contributor can tell the agent which variables exist; setting and
// deleting are the existing Secrets resource's, a Secrets Manager's (and a
// Project Manager's, who inherits it). A replace also needs Secrets: Patch,
// which the handler checks. Neither project token role holds any of them.
var (
	projectSecretsRead   = projectRead
	projectSecretsSet    = server.InProject(server.Permission{Resource: server.Secrets, Verb: server.Create})
	projectSecretsDelete = server.InProject(server.Permission{Resource: server.Secrets, Verb: server.Delete})
)

// registerProjectSecrets registers the project secret routes. No route
// returns a value.
func registerProjectSecrets(router *server.Router, a *server.ProjectSecretAPI) error {
	for _, x := range []struct {
		op server.Operation
		h  func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "list-project-secrets", Method: http.MethodGet, Path: server.ProjectSecretsPath,
			Summary:     "List a project's secrets, by name",
			Description: "Names and who set them, never a value: no route returns one. Needs Projects: Read in the project; any token is refused.",
			Permission:  projectSecretsRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.List) }},
		{server.Operation{
			OperationID: "set-project-secret", Method: http.MethodPut, Path: server.ProjectSecretPath,
			Summary:     "Set or replace a project secret",
			Description: "Stores value, sealed, as the environment variable name in every session launched in the project from now on; a running session keeps what it started with: restart the session (POST .../restart, IMM-2641) to apply it now. The value is write-only: the answer carries the name only. Every value is redacted from the session's output and the harness's logs whatever its name (a value shorter than 8 characters is not). Needs Secrets: Create in the project, and Secrets: Patch too to replace an existing name's value (403 without it); every token (project, organization and install) is refused. 422 for a reserved or malformed name, an empty value or one over 8192 bytes, or a project that already has 50 secrets. Each change writes an audit event (kind secret).",
			Permission:  projectSecretsSet,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Set) }},
		{server.Operation{
			OperationID: "delete-project-secret", Method: http.MethodDelete, Path: server.ProjectSecretPath,
			Summary:     "Delete a project secret",
			Description: "The next session launched in the project does not get it; a running one keeps the value it started with: restart the session (POST .../restart, IMM-2641) to apply it now. 404 for a name the project does not have. Needs Secrets: Delete in the project; every token (project, organization and install) is refused. Writes an audit event (kind secret).",
			Permission:  projectSecretsDelete,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Delete) }},
		{server.Operation{
			OperationID: "list-project-audit-events", Method: http.MethodGet, Path: server.ProjectAuditEventsPath,
			Summary:     "List the changes to a project's secrets, egress, images or agent instructions",
			Description: "Newest first, at most 100, of one kind: secret (the default; set, replace, delete, by name), egress (enable, disable, the allow-list entry as subject, IMM-2464) image (enable, disable, default, the image's name and id as subject, IMM-2482) instructions (set, delete; IMM-2566) mcp_server (set, replace, delete; the server's name as subject, IMM-2673) or session_model (set; `session <id>: <old> to <new>` as subject, IMM-2716), session_image (set; `session <id>: <old image> to <new image>` as subject, IMM-2780). Who changed what and how, never a value. Needs Projects: Read in the project; any token is refused.",
			Permission:  projectSecretsRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.AuditEvents) }},
	} {
		x.op.Tags = []string{"project-secrets"}
		if err := x.h(router, x.op); err != nil {
			return err
		}
	}
	return nil
}

// The project MCP server permissions (IMM-2673, epic IMM-2672): every
// member reads the list (a Contributor's ProjectMCPServers: Read); a Project
// Manager, and the roles above one, registers, edits and removes a server.
// Neither project token role nor a custom token holds any of them. No route
// returns a token, a client secret or any ciphertext.
var (
	projectMCPRead   = server.InProject(server.Permission{Resource: server.ProjectMCPServers, Verb: server.Read})
	projectMCPCreate = server.InProject(server.Permission{Resource: server.ProjectMCPServers, Verb: server.Create})
	projectMCPPatch  = server.InProject(server.Permission{Resource: server.ProjectMCPServers, Verb: server.Patch})
	projectMCPDelete = server.InProject(server.Permission{Resource: server.ProjectMCPServers, Verb: server.Delete})
)

// registerProjectMCPServers registers the project MCP server routes.
func registerProjectMCPServers(router *server.Router, a *server.ProjectMCPServerAPI) error {
	tags := []string{"project-mcp-servers"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "list-project-mcp-servers", Method: http.MethodGet, Path: server.ProjectMCPServersPath,
			Summary:     "List a project's MCP servers",
			Description: "The remote MCP servers the project's sessions may use, by name, with each one's status. oauth_connected and client_secret_set say whether a token and a client secret are stored; no route returns either. Needs ProjectMCPServers: Read in the project (every member); every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPRead,
		}, a.List),
		server.Register(router, server.Operation{
			OperationID: "create-project-mcp-server", Method: http.MethodPost, Path: server.ProjectMCPServersPath,
			Summary:     "Register an MCP server for a project",
			Description: "Stores the server and writes an audit event (kind mcp_server). The url must be https and public: 422 for a loopback, private, link-local, shared, multicast or cluster address (the host is resolved and every address checked), for a user name, password or query in the url, and for a name or field the rules refuse; 409 for a name the project already uses. An oauth server starts needs_auth; connect it with the OAuth routes. The connection is shared: every member's sessions act as the person who connects it. Needs ProjectMCPServers: Create in the project (a Project Manager); every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPCreate, DefaultStatus: http.StatusCreated,
		}, a.Create),
		server.Register(router, server.Operation{
			OperationID: "get-project-mcp-server", Method: http.MethodGet, Path: server.ProjectMCPServerPath,
			Summary:     "Read one of a project's MCP servers",
			Description: "404 for a server the project does not have. Needs ProjectMCPServers: Read in the project; every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPRead,
		}, a.Get),
		server.Register(router, server.Operation{
			OperationID: "patch-project-mcp-server", Method: http.MethodPatch, Path: server.ProjectMCPServerPath,
			Summary:     "Change a project's MCP server",
			Description: "Edits the url, transport, auth kind, header fields and enabled flag; the name is fixed. A new url or auth kind drops the OAuth connection (a token is never sent to an endpoint it was not issued for) and resets the status. A changed url is checked as on create. Writes an audit event. 503 while the server's sign-in is busy; try again. Needs ProjectMCPServers: Patch in the project; every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPPatch,
		}, a.Patch),
		server.Register(router, server.Operation{
			OperationID: "delete-project-mcp-server", Method: http.MethodDelete, Path: server.ProjectMCPServerPath,
			Summary:     "Remove a project's MCP server",
			Description: "Removes the server and its OAuth connection and writes an audit event. A running session keeps the server it started with. 404 for a server the project does not have. 503 while the server's sign-in is busy; try again. Needs ProjectMCPServers: Delete in the project; every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPDelete,
		}, a.Delete),
		server.Register(router, server.Operation{
			OperationID: "put-project-mcp-server-override", Method: http.MethodPut, Path: server.ProjectMCPOverridePath,
			Summary:     "Turn an inherited MCP server off for a project",
			Description: "For a server the project inherits from its organization or the installation (a project's own server has its enabled flag, 404 here). enabled false stores the project's choice not to use it: sessions launched from now on are not offered it, and a running session keeps what it started with. enabled true is the same as DELETE. The server's own enabled flag still decides first, so an override can only turn a server off. Writes an audit event (kind mcp_server, action disable or enable). Needs ProjectMCPServers: Patch in the project (a Project Manager); every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPPatch,
		}, a.PutOverride),
		server.Register(router, server.Operation{
			OperationID: "delete-project-mcp-server-override", Method: http.MethodDelete, Path: server.ProjectMCPOverridePath,
			Summary:     "Use an inherited MCP server in a project again",
			Description: "Removes the project's choice, so it inherits the server as its tier set it. Idempotent: 200 with the server whether or not a choice was stored, and only a change is audited. 404 for a server the project does not inherit. Needs ProjectMCPServers: Patch in the project; every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPPatch,
		}, a.DeleteOverride),
		server.Register(router, server.Operation{
			OperationID: "get-project-mcp-server-tools", Method: http.MethodGet, Path: server.ProjectMCPToolsPath,
			Summary:     "List an MCP server's tools and the project's selection",
			Description: "The tools the server lists now (name and a short description) and which of them the project's sessions load: all true is every tool, including ones the server adds later; otherwise selected names the chosen tools. A server that cannot be listed (not connected, off, unreachable) still answers 200 with the selection and tools_error in fixed words. 404 for a server the project does not have (a personal server included). Needs ProjectMCPServers: Read in the project; every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPRead,
		}, a.GetTools),
		server.Register(router, server.Operation{
			OperationID: "put-project-mcp-server-tools", Method: http.MethodPut, Path: server.ProjectMCPToolsPath,
			Summary:     "Choose which of an MCP server's tools the project's sessions load",
			Description: "all true stores no selection (every tool, today's behaviour). all false with tools stores exactly those names (1 to 500; 422 otherwise). Sessions launched from now on register only the selected tools, and the API refuses a call to any other tool of the server at once, in a running session too; always-allow rules and per-call asks still apply to the tools that remain. Writes an audit event (kind mcp_server, action set or delete, subject the server's name and \"tools\"); clearing a selection that was not stored changes and audits nothing. Needs ProjectMCPServers: Patch in the project (a Project Manager); every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPPatch,
		}, a.PutTools),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}

// registerProjectBuiltinTools registers a project's choice of a built-in MCP
// server's tools (IMM-3001), with the permissions of a user server's selection.
func registerProjectBuiltinTools(router *server.Router, a *server.ProjectBuiltinMCPToolsAPI) error {
	tags := []string{"project-mcp-servers"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "get-project-builtin-mcp-server-tools", Method: http.MethodGet, Path: server.ProjectBuiltinMCPToolsPath,
			Summary:     "List a built-in MCP server's tools and the project's selection",
			Description: "For a built-in server such as huddle_mail, the same answer as the tools route of a registered server: the tools it lists now (empty with tools_error in fixed words while the project has it off) and which of them the project's sessions load: all true is every tool, the default, including ones added later; otherwise selected names the chosen tools. 404 for a name that is not a built-in server. Needs ProjectMCPServers: Read in the project; every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPRead,
		}, a.Get),
		server.Register(router, server.Operation{
			OperationID: "put-project-builtin-mcp-server-tools", Method: http.MethodPut, Path: server.ProjectBuiltinMCPToolsPath,
			Summary:     "Choose which of a built-in MCP server's tools the project's sessions load",
			Description: "all true stores no selection (every tool, the default). all false with tools stores exactly those names (1 to 500; 422 otherwise). Sessions launched from now on register only the selected tools, and the API refuses a call to any other tool of the server at once, in a running session too. Writes an audit event (kind mcp_server, action set or delete, subject the server's name and \"tools\"); clearing a selection that was not stored changes and audits nothing. 404 for a name that is not a built-in server. Needs ProjectMCPServers: Patch in the project (a Project Manager); every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPPatch,
		}, a.Put),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}

// registerProjectHuddleMail registers a project's Huddle Mail opt-in (IMM-2755):
// the project MCP server permissions, Read to read and Patch to switch it.
func registerProjectHuddleMail(router *server.Router, a *server.ProjectHuddleMailAPI) error {
	tags := []string{"project-mcp-servers"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "get-project-huddle-mail", Method: http.MethodGet, Path: server.ProjectHuddleMailPath,
			Summary:     "Read a project's Huddle Mail opt-in",
			Description: "Whether the project has opted in to the built-in Huddle Mail server (off by default) and the state of its organization's email backend: ready, none or off. Needs ProjectMCPServers: Read in the project (every member); every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPRead,
		}, a.Get),
		server.Register(router, server.Operation{
			OperationID: "set-project-huddle-mail", Method: http.MethodPut, Path: server.ProjectHuddleMailPath,
			Summary:     "Turn a project's Huddle Mail on or off",
			Description: "enabled true offers the project's sessions launched from now on the Huddle Mail tools; 422 while the organization's email backend is not ready. enabled false removes them and drops the project's always-allow rules for them, and always works. Either is idempotent. Writes an audit event (kind mcp_server) when something changed. Needs ProjectMCPServers: Patch in the project (a Project Manager); every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPPatch,
		}, a.Set),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}

// registerProjectInstructions registers a project's agent instructions routes
// (IMM-2566): reading is Projects: Read, replacing Projects: Patch, the
// permission of every other project setting. Neither project token role
// holds either.
func registerProjectInstructions(router *server.Router, a *server.ProjectInstructionAPI) error {
	for _, x := range []struct {
		op server.Operation
		h  func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "get-project-instructions", Method: http.MethodGet, Path: server.ProjectInstructionsPath,
			Summary:     "Read a project's agent instructions",
			Description: "The text every new session's agent gets, appended to its system prompt (the role an AGENTS.md or CLAUDE.md plays), with who last changed it and when. Empty while the project has none. Needs Projects: Read in the project; any token is refused.",
			Permission:  projectRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Get) }},
		{server.Operation{
			OperationID: "set-project-instructions", Method: http.MethodPut, Path: server.ProjectInstructionsPath,
			Summary:     "Replace a project's agent instructions",
			Description: "Replaces the text; empty clears it. Applies from each session's next launch (a create or a resume): a running harness keeps what it started with: restart the session (POST .../restart, IMM-2641) to apply it now. Huddle adds one fixed line to what the agent receives whatever the text says: that each user message starts with [From <name>], added by Huddle. 422 for text over 32768 bytes, or not valid UTF-8, or containing NUL. The same text again changes nothing. Needs Projects: Patch in the project (an Organization Manager or above); every token (project, organization and install) is refused. Writes an audit event (kind instructions, action set, or delete when cleared) and keeps the text it replaced.",
			Permission:  projectPatch,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Set) }},
	} {
		x.op.Tags = []string{"project-instructions"}
		if err := x.h(router, x.op); err != nil {
			return err
		}
	}
	return nil
}

// registerOrganizationInstructions registers an organization's agent
// instructions routes (IMM-2567): reading is Organizations: Read, replacing
// Organizations: Patch, an Organization Admin or Owner. Neither project token
// role holds either.
func registerOrganizationInstructions(router *server.Router, a *server.OrganizationInstructionAPI) error {
	for _, x := range []struct {
		op server.Operation
		h  func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "get-organization-instructions", Method: http.MethodGet, Path: server.OrganizationInstructionsPath,
			Summary:     "Read an organization's agent instructions",
			Description: "The text every new session's agent in any project of the organization gets first, before its project's own instructions, under an Organization instructions heading. Empty while the organization has none. Needs Organizations: Read in the organization (an Organization Admin or Owner); every token (project, organization and install) is refused.",
			Permission:  organizationRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Get) }},
		{server.Operation{
			OperationID: "set-organization-instructions", Method: http.MethodPut, Path: server.OrganizationInstructionsPath,
			Summary:     "Replace an organization's agent instructions",
			Description: "Replaces the text; empty clears it. Applies from each session's next launch (a create or a resume) in every project of the organization: restart a session (POST .../restart, IMM-2641) to apply it now, since a running harness keeps what it started with. A project cannot remove or override it, only add its own after it. 422 for text over 32768 bytes, invalid UTF-8 or NUL, or text that would leave one of the organization's projects over the combined limit of 40960 bytes with its own. The same text again changes nothing. Needs Organizations: Patch in the organization (an Organization Admin or Owner); every token (project, organization and install) is refused. Writes an audit event (kind instructions, action set, or delete when cleared) and keeps the text it replaced.",
			Permission:  organizationPatch,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Set) }},
	} {
		x.op.Tags = []string{"organization-instructions"}
		if err := x.h(router, x.op); err != nil {
			return err
		}
	}
	return nil
}

// registerPersonalMCPSwitches registers the allow_personal_mcp switches of
// organizations and projects (IMM-2749). Reading is Organizations: Read or
// Projects: Read and replacing Organizations: Patch or Projects: Patch, in the
// organization or the project. A project token cannot replace one (the handler
// refuses it), whatever it holds.
func registerPersonalMCPSwitches(router *server.Router, a *server.PersonalMCPSwitchAPI) error {
	const note = " The switch is read at each launch, and setting it recomputes the servers of every running session it affects, so turning it off takes personal servers out of running sessions at once. A server's allow_write does not change it."
	for _, x := range []struct {
		op server.Operation
		h  func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "get-organization-personal-mcp", Method: http.MethodGet, Path: server.OrganizationPersonalMCPPath,
			Summary:     "Read an organization's allow_personal_mcp switch",
			Description: "Whether sessions in the organization's projects may attach their starter's personal MCP servers. Personal servers attach only when the organization and the project both allow them. Off by default in a team organization, on in a personal one. Needs Organizations: Read in the organization." + note,
			Permission:  organizationRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.GetOrganization) }},
		{server.Operation{
			OperationID: "set-organization-personal-mcp", Method: http.MethodPut, Path: server.OrganizationPersonalMCPPath,
			Summary:     "Set an organization's allow_personal_mcp switch",
			Description: "Turns the organization's switch on or off. Turning it on lets an agent that reads project files use a person's own accounts (a personal Gmail, say), so it can carry project data out: leave it off for an organization whose projects are shared. Needs Organizations: Patch in the organization (an Organization Admin or Owner); every token (project, organization and install) is refused." + note,
			Permission:  organizationPatch,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.SetOrganization) }},
		{server.Operation{
			OperationID: "get-project-personal-mcp", Method: http.MethodGet, Path: server.ProjectPersonalMCPPath,
			Summary:     "Read a project's allow_personal_mcp switch",
			Description: "The project's switch, the organization's, and whether both allow, which is when a launch attaches personal servers. Needs Projects: Read in the project; any token is refused." + note,
			Permission:  projectRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.GetProject) }},
		{server.Operation{
			OperationID: "set-project-personal-mcp", Method: http.MethodPut, Path: server.ProjectPersonalMCPPath,
			Summary:     "Set a project's allow_personal_mcp switch",
			Description: "Turns the project's switch on or off. It takes effect only while the organization's switch is on too. Needs Projects: Patch in the project; every token (project, organization and install) is refused." + note,
			Permission:  projectPatch,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.SetProject) }},
	} {
		x.op.Tags = []string{"personal-mcp-switches"}
		if err := x.h(router, x.op); err != nil {
			return err
		}
	}
	return nil
}

// The permissions of an organization's email backend routes (IMM-2753),
// folded into the integration resources by IMM-3005 (ADR 0004 section 7.1):
// reading is OrganizationIntegrations: Read and replacing it or sending the
// test message OrganizationIntegrations: Patch, an Organization Admin or
// Owner, the same people who held OrganizationEmail. Neither project token
// role holds either. They are the variables the integration routes use.
var (
	organizationEmailRead  = organizationIntegrationsRead
	organizationEmailPatch = organizationIntegrationsPatch
)

// registerOrganizationEmail registers an organization's email backend routes.
func registerOrganizationEmail(router *server.Router, a *server.OrganizationEmailAPI) error {
	for _, x := range []struct {
		op server.Operation
		h  func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "get-organization-email", Method: http.MethodGet, Path: server.OrganizationEmailPath,
			Summary:     "Read an organization's email backend",
			Description: "The organization's email backend, AWS SES or SMTP, and its sender settings, as `configured: false` while it has none. The answer never carries a secret: it says only whether a secret access key or a password is stored (has_secret, has_password). Needs OrganizationIntegrations: Read in the organization (an Organization Admin or Owner); every token (project, organization and install) is refused.",
			Permission:  organizationEmailRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Get) }},
		{server.Operation{
			OperationID: "set-organization-email", Method: http.MethodPut, Path: server.OrganizationEmailPath,
			Summary:     "Replace an organization's email backend",
			Description: "Replaces the backend. kind ses needs ses.region, ses.access_key_id and, the first time and whenever the access key id changes, ses.secret_access_key. kind smtp needs smtp.host (a public name or address), smtp.port and smtp.tls (starttls or implicit; there is no plaintext mode), and optionally smtp.username with smtp.password, which is kept when left out only while host, port and username are unchanged. A secret is write-only and sealed. sender_address is the From address; with sender_domain (a domain the organization controls) a project's mail may come from address_template (default {project}.{org}) at it. 422 for anything invalid, including an SMTP host that is not a public address. Needs OrganizationIntegrations: Patch in the organization (an Organization Admin or Owner); every token (project, organization and install) is refused. Writes an audit event (kind email, action set) that never carries a secret.",
			Permission:  organizationEmailPatch,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Set) }},
		{server.Operation{
			OperationID: "test-organization-email", Method: http.MethodPost, Path: server.OrganizationEmailTestPath,
			Summary:     "Send a test email to yourself through an organization's email backend",
			Description: "Sends one message through the saved backend (enabled or not) to the caller's own address and to no other. 409 while the organization has no backend, 422 when the caller has no verified email address (the session keeps one only when the provider verified it), 429 over 5 tests every 10 minutes for the organization, and 502 when it does not send: a fixed text when the SMTP server cannot be reached (no address, banner or certificate detail), else the backend's own refusal with any secret removed. Needs OrganizationIntegrations: Patch in the organization (an Organization Admin or Owner); every token (project, organization and install) is refused.",
			Permission:  organizationEmailPatch,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Test) }},
	} {
		x.op.Tags = []string{"organization-email"}
		if err := x.h(router, x.op); err != nil {
			return err
		}
	}
	return nil
}

// The permissions of an organization's integration routes (IMM-2995, ADR
// 0004): reading is OrganizationIntegrations: Read, the one PUT that installs
// or replaces is Patch and removing is Delete, an Organization Admin or Owner.
// Create is held with them but guards no route yet: the PUT cannot tell an
// install from a change before it runs. No token holds any of them.
var (
	organizationIntegrationsRead   = server.InOrganization(server.Permission{Resource: server.OrganizationIntegrations, Verb: server.Read})
	organizationIntegrationsPatch  = server.InOrganization(server.Permission{Resource: server.OrganizationIntegrations, Verb: server.Patch})
	organizationIntegrationsDelete = server.InOrganization(server.Permission{Resource: server.OrganizationIntegrations, Verb: server.Delete})
)

// registerOrganizationIntegrations registers an organization's integration routes.
func registerOrganizationIntegrations(router *server.Router, a *server.OrganizationIntegrationsAPI) error {
	const never = " The answer never carries a secret: secrets_set names the secret properties that have a stored value. Every token (project, organization and install) is refused."
	for _, x := range []struct {
		op server.Operation
		h  func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "list-organization-integrations", Method: http.MethodGet, Path: server.OrganizationIntegrationsPath,
			Summary:     "List an organization's integrations",
			Description: "The integrations the organization has installed, one per kind, with their public config." + never + " Needs OrganizationIntegrations: Read in the organization (an Organization Admin or Owner).",
			Permission:  organizationIntegrationsRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.List) }},
		{server.Operation{
			OperationID: "get-organization-integration", Method: http.MethodGet, Path: server.OrganizationIntegrationPath,
			Summary:     "Read an organization's integration of one kind",
			Description: "404 while the organization has not installed that kind." + never + " Needs OrganizationIntegrations: Read in the organization (an Organization Admin or Owner).",
			Permission:  organizationIntegrationsRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Get) }},
		{server.Operation{
			OperationID: "list-organization-integration-kinds", Method: http.MethodGet, Path: server.OrganizationIntegrationKindsPath,
			Summary:     "List the integration kinds an organization can install",
			Description: "The kinds this build has compiled in, each with its display name, the levels it is configured at (global, org, project, user) with the JSON Schema of each (a writeOnly property is a secret, a readOnly one is set by the server), the kinds it requires and, for a kind with a global level, whether the deployment's global config is present and valid (never its values). An empty list while no integration is compiled in. Needs OrganizationIntegrations: Read in the organization (an Organization Admin or Owner). Every token (project, organization and install) is refused.",
			Permission:  organizationIntegrationsRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Kinds) }},
		{server.Operation{
			OperationID: "set-organization-integration", Method: http.MethodPut, Path: server.OrganizationIntegrationPath,
			Summary:     "Install or replace an organization's integration of one kind",
			Description: "Replaces the integration's public config and enabled flag and seals the secrets it is given; a secret left out keeps its stored value. Fields the server sets (a GitHub installation id, a Slack team id) are refused in config and kept as stored: an installation is bound only through the provider's own setup callback. 404 for a kind that is not registered, 409 when the GitHub installation or Slack team is already connected to another organization, 422 for anything invalid. Needs OrganizationIntegrations: Patch in the organization (an Organization Admin or Owner). Writes an audit event (kind integration, action set) that never carries a secret." + never,
			Permission:  organizationIntegrationsPatch,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Set) }},
		{server.Operation{
			OperationID: "delete-organization-integration", Method: http.MethodDelete, Path: server.OrganizationIntegrationPath,
			Summary:     "Remove an organization's integration of one kind",
			Description: "Deletes the integration, its stored secrets and every project link to it. 404 while it is not installed. Needs OrganizationIntegrations: Delete in the organization (an Organization Admin or Owner). Writes an audit event (kind integration, action delete). Every token (project, organization and install) is refused.",
			Permission:  organizationIntegrationsDelete,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Delete) }},
	} {
		x.op.Tags = []string{"organization-integrations"}
		if err := x.h(router, x.op); err != nil {
			return err
		}
	}
	return nil
}

// The permissions of a project's integration links (IMM-2999, ADR 0004
// section 7.1): every member reads the links (ProjectIntegrations: Read), a
// Project Manager links (Create) and unlinks (Delete). There is no Patch: a
// link is made or removed. Listing what a kind offers asks the provider as the
// caller, so it needs Create too.
var (
	projectIntegrationsRead   = server.InProject(server.Permission{Resource: server.ProjectIntegrations, Verb: server.Read})
	projectIntegrationsCreate = server.InProject(server.Permission{Resource: server.ProjectIntegrations, Verb: server.Create})
	projectIntegrationsDelete = server.InProject(server.Permission{Resource: server.ProjectIntegrations, Verb: server.Delete})
)

// registerProjectIntegrations registers a project's integration link routes.
func registerProjectIntegrations(router *server.Router, a *server.ProjectIntegrationsAPI) error {
	const never = " Every token (project, organization and install) is refused."
	for _, x := range []struct {
		op server.Operation
		h  func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "list-project-integrations", Method: http.MethodGet, Path: server.ProjectIntegrationsPath,
			Summary:     "List a project's integration links",
			Description: "The resources the project has linked, and the enabled organization integrations a link can be made to (empty while the organization has installed none). Needs ProjectIntegrations: Read in the project (every member)." + never,
			Permission:  projectIntegrationsRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.List) }},
		{server.Operation{
			OperationID: "list-project-integration-candidates", Method: http.MethodGet, Path: server.ProjectIntegrationCandidatesPath,
			Summary:     "List the resources an integration offers the project to link",
			Description: "Asks the organization's integration of that kind what the caller may link (a repository, a channel), each marked linked or not. 404 while the organization has not installed the kind, 422 while it is turned off or has nothing to link, 502 when the provider cannot be reached. Needs ProjectIntegrations: Create in the project (a Project Manager), not Read: it shows the provider's resources as the caller." + never,
			Permission:  projectIntegrationsCreate,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Candidates) }},
		{server.Operation{
			OperationID: "list-project-volume-classes", Method: http.MethodGet, Path: server.ProjectVolumeClassesPath,
			Summary:     "List the storage classes a project may pick for a volume",
			Description: "The classes the cluster has that the global config allows, each with its provisioner, whether it is the cluster default, and the smallest and largest volume allowed. 404 while the organization has not installed volumes, 422 while it is turned off, 502 when the cluster cannot be asked. Needs ProjectIntegrations: Read in the project (every member)." + never,
			Permission:  projectIntegrationsRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.VolumeClasses) }},
		{server.Operation{
			OperationID: "create-project-integration-link", Method: http.MethodPost, Path: server.ProjectIntegrationsPath,
			Summary:     "Link a resource to the project",
			Description: "Links the resource the organization's integration of that kind offers the caller, named by resource_kind and resource_id as the candidates route lists them. The server checks the pair with the integration and stores the integration's own label, never one from the request. 404 while the organization has not installed the kind, 409 for a resource already linked, 422 for a kind that is turned off or has nothing to link and for a resource that is not offered (the same words for one that does not exist). Writes an audit event (kind integration, action set) on the organization. Needs ProjectIntegrations: Create in the project (a Project Manager)." + never,
			Permission:  projectIntegrationsCreate, DefaultStatus: http.StatusCreated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Create) }},
		{server.Operation{
			OperationID: "get-project-integration-config", Method: http.MethodGet, Path: server.ProjectIntegrationConfigPath,
			Summary:     "Read the project's config for an integration",
			Description: "The project's own saved values for the kind's project-level JSON Schema, and which secret properties are set (never a secret). Empty and configured false when nothing is saved. 404 while the organization has not installed the kind, 422 while it is turned off or does not list the project level. Needs ProjectIntegrations: Read in the project (every member)." + never,
			Permission:  projectIntegrationsRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.GetConfig) }},
		{server.Operation{
			OperationID: "set-project-integration-config", Method: http.MethodPut, Path: server.ProjectIntegrationConfigPath,
			Summary:     "Save the project's config for an integration",
			Description: "Replaces the project's public config and sets the secrets given; a secret left out or empty keeps its stored value. Validated against the kind's project-level JSON Schema (422 with the failing properties; secrets are sealed and never echoed). Writes an audit event (kind integration, action set) on the organization. Needs ProjectIntegrations: Create in the project (a Project Manager)." + never,
			Permission:  projectIntegrationsCreate,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.SetConfig) }},
		{server.Operation{
			OperationID: "delete-project-integration-config", Method: http.MethodDelete, Path: server.ProjectIntegrationConfigPath,
			Summary:     "Remove the project's config for an integration",
			Description: "Deletes the saved config and its sealed secrets; 404 when none is saved. Writes an audit event (kind integration, action delete) on the organization. Needs ProjectIntegrations: Delete in the project (a Project Manager)." + never,
			Permission:  projectIntegrationsDelete,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.DeleteConfig) }},
		{server.Operation{
			OperationID: "delete-project-integration-link", Method: http.MethodDelete, Path: server.ProjectIntegrationLinkPath,
			Summary:     "Unlink a resource from the project",
			Description: "Removes one link of the project; 404 for a link the project does not have. Writes an audit event (kind integration, action delete) on the organization. Needs ProjectIntegrations: Delete in the project (a Project Manager)." + never,
			Permission:  projectIntegrationsDelete,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Delete) }},
	} {
		x.op.Tags = []string{"project-integrations"}
		if err := x.h(router, x.op); err != nil {
			return err
		}
	}
	return nil
}

// registerUserIntegrations registers the signed-in user's own integration
// connection routes (IMM-3002): Authenticated, so any signed-in user sees and
// revokes their own, and every token is refused. There is no connect route: a
// provider's callback stores the tokens server-side.
func registerUserIntegrations(router *server.Router, a *server.UserIntegrationsAPI) error {
	const own = " Any signed-in user, for their own connections only (another user's id is 404); every token is refused. No answer carries a token."
	for _, x := range []struct {
		op server.Operation
		h  func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "list-my-integration-connections", Method: http.MethodGet, Path: server.MeIntegrationsPath,
			Summary:     "List your integration connections",
			Description: "The accounts you have connected to an organization's integration (your Google account, your Slack user): the kind, the account label, the scopes and the status." + own,
			Permission:  server.Authenticated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.List) }},
		{server.Operation{
			OperationID: "set-my-integration-config", Method: http.MethodPut, Path: server.MeIntegrationPath,
			Summary:     "Save your own config for an integration",
			Description: "Replaces your public values and sets the secrets given for the kind's user-level JSON Schema; a secret left out or empty keeps its stored value. 422 for a kind that does not list the user level or is turned off, and for values the schema refuses. No answer carries a secret." + own,
			Permission:  server.Authenticated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.SetConfig) }},
		{server.Operation{
			OperationID: "revoke-my-integration-connection", Method: http.MethodDelete, Path: server.MeIntegrationPath,
			Summary:     "Revoke one of your integration connections",
			Description: "Deletes the connection and its stored tokens and answers 204. A connection that is not yours is 404." + own,
			Permission:  server.Authenticated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Revoke) }},
	} {
		x.op.Tags = []string{"integrations"}
		if err := x.h(router, x.op); err != nil {
			return err
		}
	}
	return nil
}

// egressDiscover is the permission of the egress discovery route (ADR 0002
// D6): ProjectEgress: Create, the right to add a target to the project's
// allow-list, so the cluster's Service list is shown only to those who can
// act on it, an Organization Admin and an Owner. Not a Project Manager, and
// neither project token role.
var egressDiscover = server.InProject(server.Permission{Resource: server.ProjectEgress, Verb: server.Create})

// registerEgressDiscovery registers the egress discovery route.
func registerEgressDiscovery(router *server.Router, a *server.EgressDiscoveryAPI) error {
	return server.Register(router, server.Operation{
		OperationID: "list-discovered-egress",
		Method:      http.MethodGet,
		Path:        server.ProjectEgressDiscoveredPath,
		Summary:     "List the namespaces and Services a project's egress could allow",
		Description: "Every namespace in the cluster outside the hard floor (kube-system, kube-public, kube-node-lease, ingress-nginx, registry, woodpecker, argocd, longhorn-system, crossplane-system, cilium-secrets, common-secrets, pai, and every namespace starting huddle or proj-), with its Services and one row per Service port, each marked selectable or not with the reason: no selector, not TCP, a target port the EndpointSlices do not resolve to one number, or a backend on the host network. A namespace or Service labelled huddle-go/hidden=true is left out. Discovery grants nothing: a project reaches only the targets on its allow-list. 503 while discovery is off (HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY) or still reading the cluster. Needs ProjectEgress: Create in the project (an Organization Admin or Owner); every token (project, organization and install) is refused.",
		Tags:        []string{"project-egress"},
		Permission:  egressDiscover,
	}, a.Discovered)
}

// The project egress allow-list permissions (IMM-2464, ADR 0002 D6): every
// member reads it (ProjectEgress: Read, a Contributor's, so a Project
// Manager's and above), and only an Organization Admin or Owner adds or
// removes an entry. Neither project token role holds any of them.
var (
	projectEgressRead   = server.InProject(server.Permission{Resource: server.ProjectEgress, Verb: server.Read})
	projectEgressCreate = server.InProject(server.Permission{Resource: server.ProjectEgress, Verb: server.Create})
	projectEgressDelete = server.InProject(server.Permission{Resource: server.ProjectEgress, Verb: server.Delete})
)

// registerProjectEgress registers the allow-list routes.
func registerProjectEgress(router *server.Router, a *server.ProjectEgressAPI) error {
	for _, x := range []struct {
		op server.Operation
		h  func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "list-project-egress", Method: http.MethodGet, Path: server.ProjectEgressPath,
			Summary:     "List a project's egress allow-list",
			Description: "The in-cluster namespaces and Services the project's sessions may reach, by namespace, Service and port. Nothing else in the cluster is reachable from them. Needs ProjectEgress: Read in the project (every member); every token (project, organization and install) is refused.",
			Permission:  projectEgressRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.List) }},
		{server.Operation{
			OperationID: "add-project-egress", Method: http.MethodPost, Path: server.ProjectEgressPath,
			Summary:     "Allow a namespace or a Service for a project",
			Description: "kind namespace allows every selectable Service port in the namespace, resolved at each launch, so a Service added to it later is reachable from the next launch; kind service allows the Service's selectable ports, or the one Service port named by port. kind cluster allows the whole network with no restrictions, as one allow-all rule: every namespace (Huddle's own, other projects' and the system namespaces included), the nodes and the Kubernetes API server, the LAN and the internet, on every port (IMM-3114); the hard floor does not apply to it. kind cidr (IMM-2762) allows one IPv4 or IPv6 block, or one address, with an optional protocol (tcp or udp) and ports (1 to 65535, at most 16, which need a protocol); no ports means every port. It reaches hosts outside the cluster, such as a LAN host. A block inside the cluster's own ranges (pod pool, Service range, node addresses, loopback, link-local, multicast and reserved space) is refused with 422 and the code floor, and a block that contains them is built without them; 503 while the install sets no cluster ranges (HUDDLE_RUNTIME_KUBERNETES_EGRESS_FLOOR_CIDRS). A cidr entry needs no egress discovery. Applies from each session's next launch (a create or a resume); a running one keeps the rules it started with. At each launch an entry whose target has vanished, become unselectable or hidden is left out and the session gets a notice event (kind notice) naming it, and at most 64 Service ports apply. 422, with the reason, for a namespace in the hard floor (kube-system, kube-public, kube-node-lease, ingress-nginx, registry, woodpecker, argocd, longhorn-system, crossplane-system, cilium-secrets, common-secrets, pai, and every namespace starting huddle or proj-), a hidden (huddle-go/hidden=true), missing or unselectable target (no selector, not TCP, an unresolved target port, the host network), malformed fields, or a 65th entry; 409 for an entry the list has; 503 while egress discovery is off or still reading the cluster. Needs ProjectEgress: Create in the project (an Organization Admin or Owner); every token (project, organization and install) is refused. Writes an audit event (kind egress, action enable).",
			Permission:  projectEgressCreate, DefaultStatus: http.StatusCreated,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Add) }},
		{server.Operation{
			OperationID: "delete-project-egress", Method: http.MethodDelete, Path: server.ProjectEgressEntryPath,
			Summary:     "Remove an entry from a project's egress allow-list",
			Description: "Each session of the project, running or not, stops having its rules: a running one has its NetworkPolicy updated at once, which cuts connections already open as well as blocking new ones (IMM-2771), and one whose update fails is stopped and told. Works whether or not egress discovery is on. 404 for an entry the project does not have. Needs ProjectEgress: Delete in the project (an Organization Admin or Owner); every token (project, organization and install) is refused. Writes an audit event (kind egress, action disable).",
			Permission:  projectEgressDelete,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Delete) }},
		// The internet egress toggle (IMM-2486, ADR 0002 section 10).
		{server.Operation{
			OperationID: "get-project-internet-egress", Method: http.MethodGet, Path: server.ProjectInternetEgressPath,
			Summary:     "Read a project's internet egress",
			Description: "Whether the project's sessions may reach public addresses on TCP 80 and 443 (every IPv4 address except the private, loopback, link-local, carrier-grade NAT, multicast and reserved blocks and the cluster's own ranges; no IPv6); never the LAN or the cluster's internal addresses. A cluster app published publicly is reachable at its public URL like any public site. Off by default. Needs ProjectEgress: Read in the project (every member); every token (project, organization and install) is refused.",
			Permission:  projectEgressRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.GetInternet) }},
		{server.Operation{
			OperationID: "enable-project-internet-egress", Method: http.MethodPost, Path: server.ProjectInternetEgressPath,
			Summary:     "Turn on a project's internet egress",
			Description: "Applies to each session of the project at once: a running one has its NetworkPolicy updated in place, so new connections can use it at once (IMM-2771), and a later launch gets it too. On already is not an error and changes nothing. Needs ProjectEgress: Create in the project (an Organization Admin or Owner); every token (project, organization and install) is refused. Writes an audit event (kind egress, action enable) when it changes.",
			Permission:  projectEgressCreate,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.EnableInternet) }},
		{server.Operation{
			OperationID: "disable-project-internet-egress", Method: http.MethodDelete, Path: server.ProjectInternetEgressPath,
			Summary:     "Turn off a project's internet egress",
			Description: "Each session of the project loses the internet rules: a running one has its NetworkPolicy updated at once, which cuts connections already open as well as blocking new ones (IMM-2771), and one whose update fails is stopped and told. Off already is not an error and changes nothing. Needs ProjectEgress: Delete in the project (an Organization Admin or Owner); every token (project, organization and install) is refused. Writes an audit event (kind egress, action disable) when it changes.",
			Permission:  projectEgressDelete,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.DisableInternet) }},
	} {
		x.op.Tags = []string{"project-egress"}
		if err := x.h(router, x.op); err != nil {
			return err
		}
	}
	return nil
}

// usersLookup is the permission of GET /api/v1/users (IMM-2202):
// Authenticated, any signed-in user, so everyone can see names; which
// emails are shown is decided per subject in the handler. The guard refuses
// a project token on every Authenticated route: a token's created_by is
// token:<name> and needs no lookup, and people are meant to use OAuth.
var usersLookup = server.Authenticated

// registerUsers registers the user directory route.
func registerUsers(router *server.Router, a *server.UserAPI) error {
	return server.Register(router, server.Operation{
		OperationID: "list-users",
		Method:      http.MethodGet,
		Path:        server.UsersPath,
		Summary:     "Resolve user ids to names",
		Description: "Each subject asked for that has signed in, with the name from its last sign-in. The email is included only for a global Admin, for an Organization Admin when the user is bound in that organization or one of its projects, and for the caller's own subject. A token:<name> or a subject that never signed in is left out, so show the raw subject. The only response other than GET /api/v1/me that can carry an email. Any signed-in user; every token (project, organization and install) is refused.",
		Tags:        []string{"users"},
		Permission:  usersLookup,
	}, a.List)
}

// The Admin's user routes (IMM-2256): the global Admin holds Users: Read and
// Users: Delete (IMM-2254), and nobody else does.
var (
	adminUsersRead   = server.Permission{Resource: server.Users, Verb: server.Read}
	adminUsersDelete = server.Permission{Resource: server.Users, Verb: server.Delete}
)

// registerAdminUsers registers the Admin's user list and block routes.
func registerAdminUsers(router *server.Router, a *server.AdminUserAPI) error {
	tags := []string{"admin", "users"}
	if err := server.Register(router, server.Operation{
		OperationID: "list-admin-users",
		Method:      http.MethodGet,
		Path:        server.AdminUsersPath,
		Summary:     "List every user, with their organizations and blocked state",
		Description: "Global Admin only (Users: Read), and an install token holding it; a project token and an organization token are refused. One page of the user directory in subject order, with each user's email, the slugs of the organizations they hold a binding in, and whether they are blocked. Pass next_after as after for the next page. The Admin sees every email, as GET /api/v1/users gives it.",
		Tags:        tags,
		Permission:  adminUsersRead,
	}, a.List); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "block-user",
		Method:      http.MethodPost,
		Path:        server.AdminUserBlockPath,
		Summary:     "Block a user",
		Description: "Global Admin only (Users: Delete). The user is refused at sign-in and on every route a live session reaches, loses every role binding, and their invitations are voided. 409 for yourself, for the global Admin, and for a user who is the last Organization Owner of an organization (the answer names them). 404 for a subject that never signed in. Blocking a blocked user changes nothing.",
		Tags:        tags,
		Permission:  adminUsersDelete,
	}, a.Block); err != nil {
		return err
	}
	return server.Register(router, server.Operation{
		OperationID: "unblock-user",
		Method:      http.MethodDelete,
		Path:        server.AdminUserBlockPath,
		Summary:     "Unblock a user",
		Description: "Global Admin only (Users: Delete). The user may sign in again; the bindings the block removed are not restored. Unblocking a user who is not blocked changes nothing.",
		Tags:        tags,
		Permission:  adminUsersDelete,
	}, a.Unblock)
}

// userSettingsOwn is the permission both user settings routes need
// (IMM-2014): Authenticated, any signed-in user, for their own settings
// only (the handlers read and write the caller's subject, never one from
// the request). The guard refuses a project token on every Authenticated
// route, so a token can neither read nor patch settings: they belong to a
// person, and a token is not one.
var userSettingsOwn = server.Authenticated

// registerUserSettings registers the user settings routes.
func registerUserSettings(router *server.Router, a *server.UserSettingsAPI) error {
	if err := server.Register(router, server.Operation{
		OperationID: "get-my-settings",
		Method:      http.MethodGet,
		Path:        server.MeSettingsPath,
		Summary:     "Return the signed-in user's settings",
		Description: "The caller's own settings, stored on the server so they follow the user across devices. A user who never patched them gets the defaults (every display type shown except Lifecycle, which is hidden) and a null updated_at. Any signed-in user; every token (project, organization and install) is refused.",
		Tags:        []string{"auth"},
		Permission:  userSettingsOwn,
	}, a.Get); err != nil {
		return err
	}
	return server.Register(router, server.Operation{
		OperationID: "patch-my-settings",
		Method:      http.MethodPatch,
		Path:        server.MeSettingsPath,
		Summary:     "Change the signed-in user's settings",
		Description: "Fields left out are kept (on a first patch, their defaults are kept); null is refused with 422, and so is an unknown field. Answers the whole settings as stored. Every patch, an empty one included, sets updated_at. Any signed-in user; every token (project, organization and install) is refused.",
		Tags:        []string{"auth"},
		Permission:  userSettingsOwn,
	}, a.Patch)
}

// activityCountsRead is the Admin's per-organization Activity counts (IMM-2252).
var activityCountsRead = server.Permission{Resource: server.ActivityCounts, Verb: server.Read}

// The permission each session route needs, checked in the domain of
// the project the path names (db/rbac.go grants them to project roles).
var (
	sessionsCreate = server.InProject(server.Permission{Resource: server.AgentConversations, Verb: server.Create})
	sessionsRead   = server.InProject(server.Permission{Resource: server.AgentConversations, Verb: server.Read})
	messagesCreate = server.InProject(server.Permission{Resource: server.AgentMessages, Verb: server.Create})
	// sessionsPatch renames a session (IMM-2610): a Contributor's.
	sessionsPatch = server.InProject(server.Permission{Resource: server.AgentConversations, Verb: server.Patch})
	// sessionsDelete deletes sessions (IMM-2449): a Project
	// Manager and every role above one.
	sessionsDelete = server.InProject(server.Permission{Resource: server.AgentConversations, Verb: server.Delete})
	messagesRead   = server.InProject(server.Permission{Resource: server.AgentMessages, Verb: server.Read})
	// requestsPatch changes a request's place in the queue (IMM-2025).
	// IMM-2024 adds the own variants beside it, so a sender can move their own.
	requestsPatch = server.InProject(server.Permission{Resource: server.Requests, Verb: server.Patch})
	// promptsAnswer answers a permission prompt (IMM-2011). Contributor and
	// every role above it hold it; neither project token role does.
	promptsAnswer = server.InProject(server.Permission{Resource: server.PermissionPrompts, Verb: server.Answer})
	// The project's always-allow rules (IMM-2417): a Contributor reads and
	// adds them, a Project Manager deletes them. No project token role holds
	// any.
	permissionRulesRead   = server.InProject(server.Permission{Resource: server.PermissionRules, Verb: server.Read})
	permissionRulesCreate = server.InProject(server.Permission{Resource: server.PermissionRules, Verb: server.Create})
	permissionRulesDelete = server.InProject(server.Permission{Resource: server.PermissionRules, Verb: server.Delete})
)

// registerSessions registers the project session routes.
func registerSessions(router *server.Router, c *server.SessionAPI, sessions server.SessionStore) error {
	if err := server.NewStreamReauth(router.Access, sessions, c); err != nil {
		return err
	}
	if err := server.NewListingStreamReauth(router.Access, sessions, c); err != nil {
		return err
	}
	// IMM-2933: loads one external image of a session's stream, on a tap.
	if err := server.Register(router, server.Operation{
		OperationID: "image-proxy",
		Method:      http.MethodGet,
		Path:        server.ImageProxyPath,
		Summary:     "Fetch an external image for a session's stream, through the Huddle image proxy",
		Description: "IMM-2933. The stream shows an external image only after a person taps it; this is what the tap calls. Needs AgentConversations: Read in the project, and session_id must be a session the caller reads (404 otherwise); a project, organization or install token is refused (403). The API fetches the url itself, so the image host sees the API and not the viewer. Only https on port 443 (422 otherwise), no credentials in the url; the host is resolved by the API and refused when any address is loopback, private, link-local (the metadata address included), shared (CGNAT), multicast, reserved or inside the cluster, in any IPv4-mapped or translated IPv6 form, and the checked address is the one connected to; a refused or unresolvable host is the same 502. At most 3 redirects, each judged by the same rules. 5 seconds in all and 5 MiB (413). The type is decided from the bytes and only PNG, JPEG, GIF, WebP and AVIF are served (415; SVG is refused). No cookie or credential is sent, with a generic user agent. 30 loads per person, then one every 2 seconds (429, Retry-After). The answer carries Content-Security-Policy default-src 'none', nosniff and Cache-Control private, max-age=300. Each fetch is audited in the API log with the person, session and host, never the path or query.",
		Tags:        []string{"conversations"},
		Permission:  sessionsRead,
	}, c.NewImageProxy().Fetch); err != nil {
		return err
	}
	for _, r := range []func() error{
		func() error {
			return server.Register(router, server.Operation{
				OperationID:   "create-conversation",
				Method:        http.MethodPost,
				Path:          server.ConversationsPath,
				Summary:       "Start a conversation in a project",
				Description:   "The harness launches on the project's volumes in the background; the answer comes at once with the conversation running and its first message as stored, whose prompt_id the turn that answers it carries (IMM-2198); the message is sent once the harness says Hello. The provider must exist and allow the model, and the project's allowed_providers must allow it too. Leave out provider_id and model to use the project's default, or send model alone for that model on the default provider; with no default the answer is 422. image_id chooses the harness image, one the project allows (GET .../images), else the project's default runs; the conversation keeps it on every resume, and an image the project does not allow is 422 (IMM-2483). A launch whose harness never says Hello, such as an image that will not pull, leaves a launch_failed notice event naming the image and why.",
				Tags:          []string{"conversations"},
				Permission:    sessionsCreate,
				DefaultStatus: http.StatusCreated,
			}, c.Create)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "list-project-providers",
				Method:      http.MethodGet,
				Path:        server.ProjectProvidersPath,
				Summary:     "List the providers and models a session in the project may use",
				Description: "The project's effective choices: every provider it may use, with the models it may use on each (the provider's allowed_models narrowed by the project's allowed_providers, or where neither limits them the provider's upstream list; exactly what a create may use), and its default when that is still allowed. No credentials or base URLs. It needs the same permission as starting a session, so a project token can call it for its own project.",
				Tags:        []string{"conversations"},
				Permission:  sessionsCreate,
			}, c.ListProviders)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "list-conversations",
				Method:      http.MethodGet,
				Path:        server.ConversationsPath,
				Summary:     "List a project's conversations, newest first",
				Tags:        []string{"conversations"},
				Permission:  sessionsRead,
			}, c.List)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "list-activity",
				Method:      http.MethodGet,
				Path:        server.ActivityPath,
				Summary:     "List the sessions of the projects the caller reads, newest first",
				Description: "The Activity dashboard's listing (IMM-2153): each session with its organization and project, its status and the state the dashboard shows, whether it is waiting for a person (a permission prompt or question open) or lost (missed heartbeats), the waiting command or failure text, its time in that state and its sub-agents from the live view. By default only the live sessions (running and idle); filter by status, organization, project, session, model and updated_since. Any signed-in user may call it; it lists only the sessions in projects where the caller holds AgentConversations: Read, in the project's organization or in the project (decided by permission, not membership, so a role without it, such as Provider Manager, adds none), and none for a caller who reads nowhere. An organization token holding AgentConversations: Read (Project Agent Client, or a Custom set with it) may call it too, and lists the sessions of its own organization's projects only, whatever organization_id asks for; one without it gets 403. A project token and an install token are refused (403).",
				Tags:        []string{"activity"},
				Permission:  server.Authenticated,
			}, c.Activity)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "stream-listing",
				Method:      http.MethodGet,
				Path:        server.ListingStreamPath,
				Summary:     "Stream list changes as server-sent events",
				Description: "IMM-2649: one stream per signed-in user that tells the sessions list, the Agents dialog, Activity and Queue when to read again. It sends `event: listing` at once and again whenever something the caller may read has changed: a session was started, ended, renamed, deleted, dismissed or marked read, a stop was accepted, a sub-agent was dismissed, a participant or invitation changed, a message was queued, taken in or finished, or a run stored events. The data is `{\"reason\":\"structure\"}` or `{\"reason\":\"events\"}` (a run only stored events), a category and not data, so a client can skip reads that events cannot change and wakes for events alone are at least 2 seconds apart. The signal carries no content, so it shows nothing the lists do not: read the lists through their own routes (GET /activity, /requests, /session-invitations). It is sent for the projects and organizations where the caller holds AgentConversations: Read or Requests: Read, and for changes that name the caller (an invitation). Signals for a change of structure are at least half a second apart. A harness going lost or coming back is signalled too. No client reads on a timer: it reads on each event, the first one after every connect included. A heartbeat comment every 15 seconds re-authorizes the credentials: an `event: error` with {\"reason\":\"unauthorized\",\"retry\":false} ends the stream for good. The stream ends after five minutes so the browser reconnects with fresh credentials. The broker is in memory and serves one API replica; a second replica needs Redis pub/sub or Postgres LISTEN/NOTIFY to be prompt, and 429 at 20 open streams per user; every token (project, organization and install) is refused.",
				Tags:        []string{"activity"},
				Permission:  server.Authenticated,
			}, c.StreamListing)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "list-requests",
				Method:      http.MethodGet,
				Path:        server.RequestsPath,
				Summary:     "List the request queue, per provider",
				Description: "The request queue (IMM-2024): the session messages that are queued (the agent has not taken them in) or in progress (their turn is running), each with its project, session, sender, prompt (cut to 200 characters), provider, model, state (queued or running) and position in its provider's queue (running first, then queued in the order accepted). Any signed-in user may call it; it lists only the requests in projects where the caller holds Requests: Read, in the project's organization or in the project, plus the requests the caller sent itself where it holds Requests: ReadOwn. Filter by project_id and provider_id. The queue is in memory per server: queued rows come from the database and the state of sessions in flight on the serving server is overlaid. Every token (project, organization and install) is refused.",
				Tags:        []string{"requests"},
				Permission:  server.Authenticated,
			}, c.Requests)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "get-activity-counts",
				Method:      http.MethodGet,
				Path:        server.ActivityCountsPath,
				Summary:     "Count the sessions of each organization the caller cannot read, by state",
				Description: "The Admin's view of the organizations whose sessions it does not read (IMM-2252, decision Q6): for each organization in which the caller cannot read sessions everywhere, how many sessions are running, idle, waiting for a person, needing attention, lost (not responding) or stopping now, and how many failed, were interrupted or stopped since updated_since (default 24 hours). An organization the caller reads in full is left out, and in one it reads only some projects of, those projects are left out of its counts, so this is exactly what GET /api/v1/activity does not list. There is no title, detail, model, provider, project, creator or session id, so nothing can be joined back to a session. Needs ActivityCounts: Read globally (Admin). An install token holding it may call it, and gets every organization's counts as the Admin does (it reads no session content); a project token and an organization token are refused.",
				Tags:        []string{"activity"},
				Permission:  activityCountsRead,
			}, c.ActivityCounts)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "get-conversation",
				Method:      http.MethodGet,
				Path:        server.ConversationPath,
				Summary:     "Read a conversation and its messages",
				Description: "A conversation of another project answers 404.",
				Tags:        []string{"conversations"},
				Permission:  sessionsRead,
			}, c.Get)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID:   "send-conversation-message",
				Method:        http.MethodPost,
				Path:          server.ConversationMessagesPath,
				Summary:       "Send a follow-up message to a conversation",
				Description:   "202. A message sent while a turn is in flight, or while the conversation is being resumed, is queued (queued true) and sent in order once the turns ahead of it complete and its provider has a free slot under its concurrency limit (IMM-2017). A message to an idle or interrupted conversation that is no longer in flight on this server resumes it on the same agent session (IMM-2010), so the agent remembers the earlier turns; a stopped or failed one answers 409, as does one in flight on another server.",
				Tags:          []string{"conversations"},
				Permission:    messagesCreate,
				DefaultStatus: http.StatusAccepted,
			}, c.SendMessage)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "list-project-members",
				Method:      http.MethodGet,
				Path:        server.ProjectMembersPath,
				Summary:     "List the people who can be invited to the project's sessions",
				Description: "IMM-2607. The people who can read the project's sessions (the test the invite route applies), by id and at most 200, for the Participants tab's picker and the @mention suggestions. Names come from GET /api/v1/users; no email is returned. Needs AgentConversations: Read; every token (project, organization and install) is refused.",
				Tags:        []string{"conversations", "participants"},
				Permission:  sessionsRead,
			}, c.ListProjectMembers)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "list-conversation-participants",
				Method:      http.MethodGet,
				Path:        server.ConversationParticipantsPath,
				Summary:     "List the people in a session",
				Description: "IMM-2606. The owner (who started it), the joined participants and the people invited and not yet joined, with what the caller may do here (you). A person who left or dismissed is not listed. Needs AgentConversations: Read, as reading the conversation does; a conversation of another project answers 404. Names come from GET /api/v1/users.",
				Tags:        []string{"conversations", "participants"},
				Permission:  sessionsRead,
			}, c.ListParticipants)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID:   "invite-conversation-participant",
				Method:        http.MethodPost,
				Path:          server.ConversationParticipantsPath,
				Summary:       "Invite a project member to a session",
				Description:   "IMM-2606. A participant (the starter or a joined person) or a Project Manager invites a member of the session's project, who must then join or dismiss. Answers 201 with the person's row, also when they were already in or invited (nothing changes then); a person who left or dismissed is invited again. 403 for a project token and for a caller who is not in the session; 422 for an id that is not a member of the project or not a person. Audited (project audit, kind participant, action invite). Needs AgentMessages: Create in the project.",
				Tags:          []string{"conversations", "participants"},
				Permission:    messagesCreate,
				DefaultStatus: http.StatusCreated,
			}, c.InviteParticipant)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "join-conversation",
				Method:      http.MethodPost,
				Path:        server.ConversationParticipantJoinPath,
				Summary:     "Accept the caller's invitation to a session",
				Description: "IMM-2606. The caller becomes a joined participant, and the session is in their My sessions. A repeat answers the same; 409 when they have no open invitation. Audited (action join). Needs AgentConversations: Read.",
				Tags:        []string{"conversations", "participants"},
				Permission:  sessionsRead,
			}, c.JoinSession)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "dismiss-conversation-invitation",
				Method:      http.MethodPost,
				Path:        server.ConversationParticipantDismissPath,
				Summary:     "Decline the caller's invitation to a session",
				Description: "IMM-2606. A repeat answers the same; 409 when they have no open invitation or already joined (leave instead). They can be invited again. Audited (action dismiss). Needs AgentConversations: Read.",
				Tags:        []string{"conversations", "participants"},
				Permission:  sessionsRead,
			}, c.DismissInvitation)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "leave-conversation",
				Method:      http.MethodPost,
				Path:        server.ConversationParticipantLeavePath,
				Summary:     "Leave a session the caller joined",
				Description: "IMM-2606. A repeat answers the same; 409 for the person who started the session, who stays, and for someone who never joined. They can be invited again. Audited (action leave). Needs AgentConversations: Read.",
				Tags:        []string{"conversations", "participants"},
				Permission:  sessionsRead,
			}, c.LeaveSession)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "remove-conversation-participant",
				Method:      http.MethodDelete,
				Path:        server.ConversationParticipantPath,
				Summary:     "Remove a participant or cancel an invitation",
				Description: "IMM-2606. 204. The person who started the session or a Project Manager may remove anyone but the starter (409); a participant may also cancel an invitation they made. 403 for anyone else, and for a project token. 404 when the person has no row. The row is deleted, so the person can be invited afresh. Audited (action remove). Needs AgentMessages: Create in the project.",
				Tags:        []string{"conversations", "participants"},
				Permission:  messagesCreate,
			}, c.RemoveParticipant)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "list-session-invitations",
				Method:      http.MethodGet,
				Path:        server.SessionInvitationsPath,
				Summary:     "List the sessions the caller is invited to",
				Description: "IMM-2606, for the Invitations group of My sessions (IMM-2609). The caller's open invitations (invited, not yet joined or dismissed), newest first, at most 100, each with its organization, project, title, who invited them and the message that mentioned them (cut to 500 characters). Any signed-in person may call it; every token (project, organization and install) is refused. An invitation to a project the caller can no longer read sessions in is left out. Join or dismiss one through the session's participant routes.",
				Tags:        []string{"conversations", "participants"},
				Permission:  server.Authenticated,
			}, c.ListSessionInvitations)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "list-conversation-events",
				Method:      http.MethodGet,
				Path:        server.ConversationEventsPath,
				Summary:     "Page through a conversation's events",
				Tags:        []string{"conversations"},
				Permission:  messagesRead,
			}, c.Events)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "mark-conversation-read",
				Method:      http.MethodPut,
				Path:        server.ConversationReadPath,
				Summary:     "Advance the caller's read marker of a conversation",
				Description: "IMM-2505. Body {\"seq\": n}: the highest event seq the caller has seen. The marker is the caller's own (private: nobody else's changes it, and no route shows it), only ever moves forward, so a smaller seq is a no-op that answers the stored marker, and is capped at the conversation's last stored event. 200 with {\"seq\"}, the marker after the write. It drives `unread` on GET /api/v1/activity: call it when the conversation is shown and when new events arrive while it is visible. Needs AgentConversations: Read in the project (a ReadOwn caller only for its own conversations; another's answers 404). A project token answers 403: a marker is a person's.",
				Tags:        []string{"conversations"},
				Permission:  sessionsRead,
			}, c.MarkRead)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "stream-conversation-events",
				Method:      http.MethodGet,
				Path:        server.ConversationEventsStreamPath,
				Summary:     "Stream a conversation's events as server-sent events",
				Description: "text/event-stream (IMM-2407). First the stored events after after_seq (or the Last-Event-ID header, which wins, so an EventSource reconnects where it left off), then each new event as it is stored. Every event is `id: <seq>` and `data: <the JSON object GET .../events returns for it>`, in seq order, none twice and none skipped. A `: keep-alive` comment is sent every 15 seconds. The stream ends with `event: end` (data `{\"status\":\"<stored status>\"}`) once the conversation is no longer running and its stored events are all sent; an idle conversation with no run on the server ends it too, and a client that sends another message opens a new stream from its last id. `event: error` carries {\"reason\",\"retry\"}: unauthorized (retry false: the credentials or the permission were withdrawn, checked again every 15 seconds), shutdown and stream_failed (retry true: reconnect with Last-Event-ID). A stored event that cannot be decoded is sent as `event: skipped` with its id and the stream goes on. It needs the same permission as GET .../events (a project token included), a conversation of another project or one a ReadOwn caller did not create answers 404, and at most 20 streams per user may be open (429). Events are broadcast from this server's memory with a 2 second store poll as a fallback. With state=true (IMM-2648) it also sends three typed events with no id, so Last-Event-ID is unchanged: `conversation` ({conversation, view}: the row and the live agent tree as GET .../conversations/{id} returns them), `messages` ({messages}) and `queue` ({sig}: the queue changed, so read GET /requests once, since its action flags depend on who asks). Each is sent when its content differs from what the stream last sent, all three once on connect, and the last state goes before `end`. state=true also needs AgentConversations: Read (403 otherwise, and a stream that loses it ends unauthorized). Renames and the other session routes wake a live stream when they return, so a change shows without a poll.",
				Tags:        []string{"conversations"},
				Permission:  messagesRead,
				EventStream: true,
			}, c.StreamEvents)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID:   "cancel-conversation-turn",
				Method:        http.MethodPost,
				Path:          server.ConversationCancelTurnPath,
				Summary:       "Cancel the running turn, keeping the conversation",
				Description:   "Cuts the turn the agent is running short (IMM-2452) and keeps the conversation and its harness up: the harness is sent InterruptTurn, and the turn, with every message the agent had taken into it, completes as failed with failure cancelled; its turn_completed event carries cancellation (who cancelled it and when). The messages are not requeued and the work done stays in the session history. Messages queued behind the turn are kept and run next, in the order they were sent (the harness cannot take back a message it holds), so the conversation goes idle only when nothing was queued, and then takes the next message. turn_id, when given, must be the running turn. 202 with the turn and who cancelled it; a repeat while the cut is pending answers the same and sends nothing. 404 for an unknown id or one of another project. 409: no turn is running (also when the turn ended before the cancel reached it, or turn_id is not the running turn), the turn has not started yet, a send now is cutting it, the conversation ended, or its run is on another server. 501: the conversation's harness cannot interrupt a turn (its Hello did not advertise interrupt_turn). Needs AgentMessages: Create in the project, as Stop does.",
				Tags:          []string{"conversations"},
				Permission:    messagesCreate,
				DefaultStatus: http.StatusAccepted,
			}, c.CancelTurn)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "dismiss-conversation-agent",
				Method:      http.MethodPost,
				Path:        server.ConversationAgentDismissPath,
				Summary:     "Dismiss a finished sub-agent from the Agents list",
				Description: "IMM-2625. Retires one finished (STOPPED or FAILED) sub-agent from the conversation's live agent tree now, as the 10 minute sweep would later, so it stays off the Agents list for good: it is held on the server for the life of the run, so it survives a reload and shows the same on every device. The conversation's event stream keeps every event the agent produced. A finished sub-agent that sits above a running one and the main agent cannot be dismissed. 200 with the agent's id. 404 for an unknown conversation, one of another project, or an agent the tree no longer holds (already swept or dismissed). 409: the agent has not finished, is the main agent or has a running sub-agent, the conversation's run has ended, or its run is on another server. 501: the harness session cannot retire an agent. Needs AgentMessages: Create in the project, as Stop does.",
				Tags:        []string{"conversations"},
				Permission:  messagesCreate,
			}, c.DismissAgent)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID:   "compact-conversation",
				Method:        http.MethodPost,
				Path:          server.ConversationCompactPath,
				Summary:       "Compact the conversation's context now",
				Description:   "Asks the conversation's harness to compact the agent's context now (IMM-2455), as a person typing /compact would, so a long conversation frees room before its next message. Only while the conversation is idle and its harness runs on this server. 202 with the request: compaction events follow on the event stream carrying its request_id and trigger COMPACTION_TRIGGER_MANUAL, COMPACTION_PHASE_STARTED when it begins and exactly one COMPACTION_PHASE_FINISHED when it ends, which carries error when the compaction failed or the harness refused it (the context is then as it was); after it a context_usage event, and the conversation read's context, show the new fill. Messages sent while it runs are accepted and wait, and go once it is over. A repeat while one is pending answers the first and sends nothing. 404 for an unknown id or one of another project. 409: a turn is running or a message is queued (compaction is not queued: try again once the conversation is idle), the harness has not started yet, is not running (it went idle and was stopped: send a message first), the conversation ended, or its run is on another server. 501: the conversation's harness cannot compact on request (its Hello did not advertise compact_context; unattended conversations never can, since they run no slash command). Needs AgentMessages: Create in the project, as sending a message does.",
				Tags:          []string{"conversations"},
				Permission:    messagesCreate,
				DefaultStatus: http.StatusAccepted,
			}, c.Compact)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "stop-conversation",
				Method:      http.MethodPost,
				Path:        server.ConversationStopPath,
				Summary:     "Stop a conversation, keeping it",
				Description: "Stops the conversation and answers it stopped, keeping its messages and events; messages still queued are never sent. A conversation in flight on this server has its harness stopped and is waited for (one already ending for another reason keeps that ending). One with no run anywhere, stored idle or interrupted (an idle one whose harness ended or when the API restarted, or one a restart interrupted), is marked stopped (IMM-2466); it then cannot be resumed. A resume in progress here is waited for and its run stopped. 404 for an unknown id or one of another project. 409 \"the conversation has ended\" once it has stopped or failed. 409 with a detail ending \"try again shortly\" or \"try again\" while it is in flight on another server (stored running or queued with no run here), a harness of it is still listed by the driver (idle on another server, or shutting down), or another request changed it meanwhile. 503 while it is still stopping when the request ends, or when the harnesses cannot be listed. Needs AgentMessages: Create in the project.",
				Tags:        []string{"conversations"},
				Permission:  messagesCreate,
			}, c.Stop)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "resume-conversation",
				Method:      http.MethodPost,
				Path:        server.ConversationResumePath,
				Summary:     "Resume a stopped conversation",
				Description: "Reopens a conversation a person stopped (IMM-2552): it goes back to idle with no harness running, and the next message relaunches the harness on the same SDK session, so the agent remembers the earlier turns. Starts nothing itself. Idempotent: a conversation already open (idle, interrupted, running or queued) is answered as it is, 200, whoever opened it. Messages that were queued when it stopped were dropped by the stop and stay unsent. 404 for an unknown id or one of another project. 409: the conversation failed, or is single-reply, or another request changed it meanwhile (try again). Needs AgentMessages: Create in the project, as Stop does.",
				Tags:        []string{"conversations"},
				Permission:  messagesCreate,
			}, c.Resume)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "restart-conversation",
				Method:      http.MethodPost,
				Path:        server.ConversationRestartPath,
				Summary:     "Restart a conversation's harness",
				Description: "Ends the conversation's harness and leaves the conversation idle with no harness running (IMM-2641), so its next message relaunches it on the same SDK session, keeping its history, and the new harness reads the project's secrets, instructions, image resources and network rules as they are now: a running harness keeps what it started with, and a secret set later never reaches it. It is Stop followed by a reopen, so a turn in flight ends as a stop ends it (and any sub-agent running with it), a message still queued is dropped, and it needs the same right as Stop. The permission mode is kept across it (Auto stays Auto, no reset to Ask) because the end is recorded as summary.end_reason restart, as IMM-2635 records rollout; it is never inferred. A conversation a project token created is never in Auto unless a person turned it on, so its restart keeps Ask. The launch is lazy, as a resume's: nothing is started until a message is sent. The answer is the idle conversation. 404 for an unknown id or one of another project. 409: the conversation is single-reply, has already ended (stopped or failed; a stopped one is reopened with POST .../resume), or is in flight on another server (try again). 503 while it is still stopping when the request ends. Needs AgentMessages: Create in the project, as Stop does.",
				Tags:        []string{"conversations"},
				Permission:  messagesCreate,
			}, c.Restart)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "change-conversation-model",
				Method:      http.MethodPut,
				Path:        server.ConversationModelPath,
				Summary:     "Change the model a conversation runs on",
				Description: "Body `{\"provider_id\": \"...\", \"model\": \"...\"}` (IMM-2716): the conversation runs on that provider and model from its next launch, keeping its history. `model` alone keeps the conversation's own provider; `provider_id` needs `model`. The choice is checked as a create checks it: the provider must exist and be one the project may use, and the model one the project allows on it (422 otherwise; 422 too when neither is given). A conversation whose harness is running is restarted by the same request, as POST .../restart restarts it: a turn in flight ends as a stop ends it (and any sub-agent running with it, which keeps the model it had), a message still queued is dropped, the permission mode is kept (end_reason restart), and the next message relaunches the harness on the new choice and the same SDK session. A sub-agent dispatched afterwards runs on the conversation's new model unless its dispatch names one. A conversation with no harness (idle, interrupted or stopped) only has the choice stored; it takes effect at its next launch or resume, and a stopped one stays stopped. The history lives in the project's sessions volume under the conversation's id, not under a provider or model, so it comes with the conversation across a change of model and of provider. The change is audited (project audit kind session_model, action set, subject `session <id>: <provider>/<model> to <provider>/<model>`) and stores a notice in the stream, \"Model changed from X to Y by <user>\". A choice the conversation already has changes nothing and answers 200. Answers the conversation. 404 for an unknown id or one of another project. 409: single-reply, failed, in flight on another server (try again), or changed meanwhile. 503 while it is still stopping. Needs AgentMessages: Create in the project, as Stop and restart do.",
				Tags:        []string{"conversations"},
				Permission:  messagesCreate,
			}, c.ChangeModel)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "change-conversation-image",
				Method:      http.MethodPut,
				Path:        server.ConversationImagePath,
				Summary:     "Change the image a conversation runs on",
				Description: "Body `{\"image_id\": \"...\"}` (IMM-2780): the conversation launches on that harness image from its next launch, keeping its history, as PUT .../model does for the model. The image must be one the project allows and the catalog still holds (422 otherwise; GET .../images lists them). A conversation whose harness is running is restarted by the same request, as POST .../restart restarts it: a turn in flight ends as a stop ends it (and any sub-agent running with it, which keeps the image it started with), a message still queued is dropped, the permission mode is kept (end_reason restart), and the next message relaunches the harness on the new image and the same SDK session. A sub-agent dispatched afterwards runs the conversation's new image unless its dispatch names one. A conversation with no harness (idle, interrupted or stopped) only has the image stored; it takes effect at its next launch or resume, and a stopped one stays stopped. The stored reference is the image's current catalog reference; the stock image is stored as the stock id and keeps following the deploy. The history lives in the project's sessions volume under the conversation's id, not in the image, so it comes with the conversation. The change is audited (project audit kind session_image, action set, subject `session <id>: <image> to <image>`) and stores a notice in the stream, \"Image changed from X to Y\". An image the conversation already runs changes nothing and answers 200. Answers the conversation. 404 for an unknown id or one of another project. 409: single-reply, failed, in flight on another server (try again), or changed meanwhile. 503 while it is still stopping. Needs AgentMessages: Create in the project, as Stop and restart do.",
				Tags:        []string{"conversations"},
				Permission:  messagesCreate,
			}, c.ChangeImage)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "rename-conversation",
				Method:      http.MethodPatch,
				Path:        server.ConversationPath,
				Summary:     "Rename a conversation",
				Description: "Body `{\"title\": \"...\"}` (IMM-2610). The title is trimmed, then must be 1 to 200 characters with no newline or other control character (422 otherwise, naming body.title). Answers the conversation with its new title. The change is audited (project audit kind conversation_title, action set, subject `conversation <id>: renamed to <title>`); a repeat of the same title writes none, and updated_at does not move, so the lists keep their order. Other clients see the new title on their next list or read. Needs AgentConversations: Patch in the project (a Contributor's; neither project token role holds it, so a token is 403), and then only the person who started the conversation, or one who holds AgentConversations: Delete in the project (a Project Manager and above), may rename it: 403 for anyone else. 404 for an unknown id or one of another project.",
				Tags:        []string{"conversations"},
				Permission:  sessionsPatch,
			}, c.Rename)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "get-conversation-goal",
				Method:      http.MethodGet,
				Path:        server.ConversationGoalPath,
				Summary:     "Read a conversation's goal",
				Description: "IMM-3057. Answers `{\"goal\": {...}}`: the objective, the criteria that say it is done, the status (active, met, blocked or cleared), the agent's evidence (met) or reason (blocked), who changed it last and when; `goal` is null when the conversation never had one. `proposal` (IMM-3060) is the goal an agent proposed that no person has decided yet (objective, criteria, the agent's note, who and when), or null; it changes nothing until approved. Needs AgentMessages: Read in the project and a participant of the conversation (or a Project Manager), as the events do; 404 for an unknown id or one of another project.",
				Tags:        []string{"conversations"},
				Permission:  messagesRead,
			}, c.GetGoal)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "set-conversation-goal",
				Method:      http.MethodPut,
				Path:        server.ConversationGoalPath,
				Summary:     "Set or edit a conversation's goal",
				Description: "Body `{\"objective\": \"...\", \"criteria\": \"...\"}` (IMM-3057). The objective is trimmed, then 1 to 300 characters with no newline or other control character; the criteria are optional free text, at most 4000 characters (422 naming body.objective or body.criteria otherwise). Setting replaces any goal the conversation had: the status is active again and the evidence and reason are cleared, so an edit starts the goal over. Answers the goal and stores a `goal_changed` notice in the stream, so other viewers update at once. Only a person sets a goal; an agent can only propose one and report an outcome. Needs AgentMessages: Create in the project (the right sending a prompt takes), and then only the person who started the conversation or a Project Manager: 403 for another participant or a non-participant, and for a project token on a conversation it did not start; 404 for an unknown id or one of another project.",
				Tags:        []string{"conversations"},
				Permission:  messagesCreate,
			}, c.SetGoal)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "approve-conversation-goal-proposal",
				Method:      http.MethodPost,
				Path:        server.ConversationGoalProposalApprovePath,
				Summary:     "Approve the goal an agent proposed",
				Description: "IMM-3060. Body `{\"proposed_at\": \"...\"}`, the `proposal.proposed_at` the person was shown (GET the goal). The pending proposal becomes the goal exactly as that person's PUT would set it: status active, no evidence or reason, a new version, pushed to the running harness, and a `goal_changed` notice stored. Answers the goal. 409 when the proposal was replaced since, was already decided, or none is pending (nothing changes). An agent can only propose: it has no way to approve. Needs AgentMessages: Create in the project, and then only the person who started the conversation or a Project Manager: 403 for another participant or a non-participant, and for a project token on a conversation it did not start; 404 for an unknown id or one of another project.",
				Tags:        []string{"conversations"},
				Permission:  messagesCreate,
			}, c.ApproveGoalProposal)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "reject-conversation-goal-proposal",
				Method:      http.MethodPost,
				Path:        server.ConversationGoalProposalRejectPath,
				Summary:     "Reject the goal an agent proposed",
				Description: "IMM-3060. Body `{\"proposed_at\": \"...\"}` as for approve. The pending proposal is discarded and the goal is not touched; a `goal_proposed` notice is stored so other viewers update. Answers the goal (null when there is none). 409 when the proposal was replaced since, was already decided, or none is pending. Needs the same right as approve: AgentMessages: Create, and then only the person who started the conversation or a Project Manager.",
				Tags:        []string{"conversations"},
				Permission:  messagesCreate,
			}, c.RejectGoalProposal)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "clear-conversation-goal",
				Method:      http.MethodDelete,
				Path:        server.ConversationGoalPath,
				Summary:     "Clear a conversation's goal",
				Description: "IMM-3057. The goal's status becomes cleared and its objective is kept for the record. Answers the goal, and stores a `goal_changed` notice in the stream. Idempotent: a goal already cleared, or none, changes nothing (the answer is that goal, or null). Needs AgentMessages: Create in the project (the right sending a prompt takes), and then only the person who started the conversation or a Project Manager: 403 for another participant or a non-participant, and for a project token on a conversation it did not start; 404 for an unknown id or one of another project.",
				Tags:        []string{"conversations"},
				Permission:  messagesCreate,
			}, c.ClearGoal)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "share-conversation-subscription",
				Method:      http.MethodPut,
				Path:        server.ConversationSubscriptionSharePath,
				Summary:     "Let participants message a conversation on your Claude subscription",
				Description: "For a conversation that runs on the caller's own Claude subscription (IMM-2958). A message to it spends the owner's plan, so by default only the owner can send one; this lets the conversation's other participants message it as well, until the owner undoes it with DELETE. Resuming it stays the owner's alone. Project tokens never message it. **Sharing is a trust decision.** The agent in the session can read the subscription's login (the credential and its refresh token) through its Bash tool, since the file tools are denied that folder but Bash is not, so anyone who can message the conversation, and any prompt injection that reaches it, can reach the credential. Share only with people you would hand the login to. Idempotent. 403 unless the caller started the conversation, 409 for a conversation that does not run on a subscription, 404 for an unknown id or one of another project. Needs AgentMessages: Create in the project.",
				Tags:        []string{"conversations"},
				Permission:  messagesCreate,
			}, c.ShareSubscription)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "unshare-conversation-subscription",
				Method:      http.MethodDelete,
				Path:        server.ConversationSubscriptionSharePath,
				Summary:     "Stop letting participants message a conversation on your Claude subscription",
				Description: "Undoes PUT .../subscription-share. Idempotent. The same rules: 403 unless the caller started the conversation, 409 for a conversation that does not run on a subscription, 404 for an unknown id or one of another project. Needs AgentMessages: Create in the project.",
				Tags:        []string{"conversations"},
				Permission:  messagesCreate,
			}, c.UnshareSubscription)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "dismiss-conversation",
				Method:      http.MethodPost,
				Path:        server.ConversationDismissPath,
				Summary:     "Move a failed or interrupted conversation to History",
				Description: "Takes a failed or interrupted conversation out of the Sessions dashboard's active list (IMM-2618), where it stays until a person does this. Its status does not change (a failed conversation is still never resumable) and nothing is deleted: one record notes the move, and the conversation read answers dismissed true. The move ends when the status next changes, so an interrupted conversation that is resumed and later fails again is back in the active list. Idempotent. 404 for an unknown id or one of another project. 409 for any other status (stop an open conversation instead; a stopped one is in History already) Needs AgentMessages: Create in the project, as Stop does.",
				Tags:        []string{"conversations"},
				Permission:  messagesCreate,
			}, c.Dismiss)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "delete-conversation",
				Method:      http.MethodDelete,
				Path:        server.ConversationPath,
				Summary:     "Delete a conversation",
				Description: "Deletes the conversation for good, with its messages, events and attachment records (IMM-2449); files staged in the project's folder stay. A conversation in flight on this server (running, queued for a provider slot, or idle with its harness up) is stopped first, as Stop stops it, which gives back the provider slot it held or waited for. A message sent while it is being deleted answers 404, and an open event stream ends with `event: end` and status deleted. Once it has stopped, the delete itself runs detached from the request. 204. 404 for an unknown id or one of another project; 409 while it is in flight on another server, being resumed, or (with no run here) while the harness driver still lists a harness for it, such as an idle conversation on another server (a best-effort check: a harness launching at the same moment may not be listed yet, though its resume's claim then fences the delete); try again shortly. 503 if the request ends before it has stopped, or the harnesses cannot be listed. Needs AgentConversations: Delete in the project (a Project Manager).",
				Tags:        []string{"conversations"},
				Permission:  sessionsDelete,
			}, c.Delete)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "delete-conversations",
				Method:      http.MethodDelete,
				Path:        server.ConversationsPath,
				Summary:     "Delete a project's conversations by status",
				Description: "Deletes the oldest limit (1 to 100, required unless dry_run) of the project's conversations whose stored status is one of status (at least one; queued clears the project's queue of conversations waiting for a provider slot), each as DELETE .../conversations/{conversationID} does. dry_run=true deletes nothing and answers matched, for a confirmation; send the number it named as limit. The driver's live harnesses are listed once for the call, before anything is stopped (503 if that fails, with nothing changed), and each conversation with no run here is checked against that listing (best effort, as for a single delete). The runs on this server among them are asked to stop together; the call then works detached from the request within a 30-second budget. Answers matched, deleted, skipped (in flight on another server, a harness still up, busy or starting, or still stopping when the budget ran out), stopped_ids (stopped by this call but not deleted: delete each by id) and has_more when matched is more than limit. 422 without limit on a real delete. 404 for an unknown project. Needs AgentConversations: Delete in the project (a Project Manager).",
				Tags:        []string{"conversations"},
				Permission:  sessionsDelete,
			}, c.DeleteMany)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "process-next-conversation-message",
				Method:      http.MethodPost,
				Path:        server.ConversationMessageProcessNextPath,
				Summary:     "Move a queued request to the top of the queue",
				Description: "The message is sent before every message accepted earlier that is not sent yet, behind whatever the agent is already working on, and, when the conversation waits for a slot under its provider's concurrency limit, the wait moves to the front of the provider's line. The order is stored, so a resume keeps it. Repeating it for a message already at the top changes nothing and answers the same. 404: no such message in the project. 409: the message is not queued (the agent took it in, or it was never sent), the agent's harness already holds it, the conversation ended, or its run lives on another server.",
				Tags:        []string{"conversations"},
				Permission:  requestsPatch,
			}, c.ProcessNext)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "send-now-conversation-message",
				Method:      http.MethodPost,
				Path:        server.ConversationMessageSendNowPath,
				Summary:     "Send a queued request now, interrupting the running one",
				Description: "For a message that waits for the running turn to end (held by the server, for instance with attachments, or sent to the harness and not yet taken in by the agent): the turn is interrupted (the harness completes it, and the messages the agent had taken into it, as failed with turn_interrupted and keeps running; they are not requeued and the work done stays in the session history), and the waiting messages are taken in at once. Messages the harness already holds run next in the order they were sent (they are not reordered); a message the server held goes to the harness at once, ahead of other held ones, with the provider slot the cut turn held. With no turn running it does what process next does. Another conversation is never interrupted. 404: no such message in the project, or (PatchOwn) the turn to cut holds another sender's request. 409: the message is not queued, the conversation ended or its run lives on another server, the harness does not support interrupting a turn, the running turn has not started yet, or an interrupt of the conversation is already in progress. Process next answers 409 while an interrupt is in progress.",
				Tags:        []string{"conversations"},
				Permission:  requestsPatch,
			}, c.SendNow)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "cancel-conversation-message",
				Method:      http.MethodPost,
				Path:        server.ConversationMessageCancelPath,
				Summary:     "Cancel a queued request before it is sent",
				Description: "Cancels one queued message (IMM-2786) the agent's harness does not hold yet. The message is kept in the conversation, settled as failed with `failure` cancelled and the error `cancelled before it was sent`, and is never sent; the others keep their order, and the conversation goes idle when nothing else is left to run. Answers the message. The same permission walk as process next. 404: no such message in the project, or (PatchOwn) another sender's. 409: the message is not queued (the agent took it in, or it was cancelled or never sent), the agent's harness already holds it (it cannot be taken back; use cancel turn once the agent runs it), the conversation ended or its run lives on another server, a send now is cutting the turn, or the conversation is single-reply. A repeat answers 409. Logged with who cancelled it.",
				Tags:        []string{"conversations"},
				Permission:  requestsPatch,
			}, c.CancelQueued)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "redirect-conversation-message",
				Method:      http.MethodPost,
				Path:        server.ConversationMessageRedirectPath,
				Summary:     "Move a queued request to another provider or model",
				Description: "The provider and model belong to the conversation, so this moves the whole conversation to provider_id and/or model, effective from its next turn: its harness is relaunched on the new choice and resumes the conversation's session, which keeps the agent's history, and the conversation leaves the old provider's slot line for the new one's. Allowed only while no turn of the conversation is running. Body: model alone keeps the conversation's provider; provider_id (an id or a name) needs model. 404: no such message in the project. 409: the message is not queued, a turn is running, the harness is still starting, the conversation ended or its run lives on another server, or it changed meanwhile (try again). 422: neither field given, or the project may not use the provider or model (the checks of a create), or a queued message has a temperature the new provider refuses. Repeating it with the choice the conversation already has changes nothing.",
				Tags:        []string{"conversations"},
				Permission:  requestsPatch,
			}, c.Redirect)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "answer-permission-prompt",
				Method:      http.MethodPost,
				Path:        server.ConversationPermissionPath,
				Summary:     "Allow or deny a tool call the conversation's agent is holding",
				Description: "The request must be pending in the live view (its permission_requests). 409 when it is not: already answered, its agent ended or lost contact, or the conversation is not in flight here. The harness's permission_resolved event records how the call ended.",
				Tags:        []string{"conversations"},
				Permission:  promptsAnswer,
			}, c.AnswerPermission)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "always-allow-permission-prompt",
				Method:      http.MethodPost,
				Path:        server.ConversationAlwaysAllowPath,
				Summary:     "Allow a tool call and store a rule for the project (Always allow)",
				Description: "Allows the held call and stores a rule so later matching calls in every conversation of the project run without a prompt until the rule is deleted. The rule is one the request lists in always_allow, named by suggestion_id (empty for the one built from the call); no other rule can be sent. For a compound Bash call (IMM-2580) the options are `compound` and `compound-exact`, each storing one rule per part that no stored rule allows yet, and the answer's `rules` lists them all. 422 when no such rule is on offer or it may not be stored (a rule for a personal or Huddle Mail tool, a tool no rule can name such as AskUserQuestion or a sub-agent tool, or a Bash or WebFetch pattern the harness cannot enforce; a whole-tool rule is accepted for any other tool). 409 when the request is not pending (nothing is stored) or the harness cannot take project rules. Needs PermissionRules: Create and PermissionPrompts: Answer in the project (403 without either); every token (project, organization and install) is refused. undelivered_conversations lists running conversations that did not take the new list.",
				Tags:        []string{"conversations"},
				Permission:  permissionRulesCreate,
			}, c.AlwaysAllow)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "list-project-permission-rules",
				Method:      http.MethodGet,
				Path:        server.ProjectPermissionRulesPath,
				Summary:     "List a project's always-allow rules",
				Description: "The project's EFFECTIVE always-allow rules (IMM-2906): its own, its organization's and the installation's, oldest first, each with its tier and switched_off (the project turned an inherited rule off with PUT .../{ruleID}/override). A rule held at more than one tier is listed once, at the narrowest. Until IMM-2907 a session receives only the project's own rules: an inherited rule is listed here but not yet enforced. Needs PermissionRules: Read in the project.",
				Tags:        []string{"conversations"},
				Permission:  permissionRulesRead,
			}, c.ListPermissionRules)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID:   "create-project-permission-rule",
				Method:        http.MethodPost,
				Path:          server.ProjectPermissionRulesPath,
				Summary:       "Add an always-allow rule to a project",
				Description:   "Stores a rule from project settings (IMM-2900) without a prompt to answer, and gives every running session of the project the new list at once, so the next matching call runs without a prompt. The rule is checked as Always allow on a prompt is: 422 for a tool name that is not a tool's own name (a pattern belongs in rule_content), a tool no rule can name (AskUserQuestion and the sub-agent tools), a Bash rule with a wildcard, pipe, separator or substitution, a WebFetch rule that is not domain:<host>, a rule for a personal (mcp__my_) or Huddle Mail tool, and an MCP rule for a server the project does not have. A rule the project already has is returned as it was (a rule it inherits does not count: it is stored again as the project's own). undelivered_conversations lists running conversations that did not take the new list. Needs PermissionRules: Create in the project (a Contributor or above); every token is refused.",
				Tags:          []string{"conversations"},
				Permission:    permissionRulesCreate,
				DefaultStatus: http.StatusCreated,
			}, c.CreatePermissionRule)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "delete-project-permission-rule",
				Method:      http.MethodDelete,
				Path:        server.ProjectPermissionRulePath,
				Summary:     "Delete an always-allow rule",
				Description: "Removes the rule and gives every running session of the project the new list at once, so the next call it allowed is asked about again. A session that cannot be told after retries is stopped and listed in stopped_conversations, so a deleted rule never keeps allowing. 404 for a rule the project does not have, which includes a rule it inherits from its organization or the installation: that one is deleted at its own tier, or switched off for the project with PUT .../{ruleID}/override. Needs PermissionRules: Delete in the project (a Project Manager).",
				Tags:        []string{"conversations"},
				Permission:  permissionRulesDelete,
			}, c.DeletePermissionRule)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "set-conversation-permission-mode",
				Method:      http.MethodPut,
				Path:        server.ConversationPermissionModePath,
				Summary:     "Set a conversation's permission mode (Ask, Auto-accept edits or Auto)",
				Description: "Body `{\"mode\": \"ask\" | \"accept_edits\" | \"auto\"}` (IMM-2581, IMM-2579). In accept_edits a Write, Edit, MultiEdit or NotebookEdit whose target is inside the conversation's working directory (checked by text, with no `..`, and by the harness's own resolution of symlinks) is allowed at once with no prompt, recorded as a permission_requested then a permission_resolved with answered_by PERMISSION_ANSWERER_AUTO_EDITS, and every other call is asked as in ask; every edit inside the directory is allowed, including under .git and .claude. In auto every tool call the agent is held on is allowed at once, with no prompt; each is still in the conversation stream as a permission_requested followed by a permission_resolved with answered_by PERMISSION_ANSWERER_AUTO. It does not widen what the harness decides itself: a tool the session's allowlist leaves out, a session deny rule, an unattended conversation and the pod's own limits stay as they are, and a project always-allow rule still answers first. Turning auto or accept_edits on allows the prompts the conversation already holds that the mode allows (allowed_pending counts them, for a conversation running on this server; another server's run takes the change within seconds, and a conversation with no harness takes it at its next launch). Every change that alters the mode writes a project audit row (kind permission_mode, `conversation <id>: ask -> auto`); a repeat writes none. Needs PermissionPrompts: Answer in the project, which is all that going back to ask takes; turning auto or accept_edits on also needs PermissionRules: Create (403 without either; a project token has neither). 404 for another project's conversation.",
				Tags:        []string{"conversations"},
				Permission:  promptsAnswer,
			}, c.SetSessionPermissionMode)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "get-project-permission-mode",
				Method:      http.MethodGet,
				Path:        server.ProjectPermissionModePath,
				Summary:     "Read a project's default permission mode",
				Description: "The mode a new session of the project starts in (IMM-2581, IMM-2928). `mode` is what a new session gets, the nearest of the project, its organization and the install, else ask, and `source` the tier it comes from; `own_mode` is the project's own setting (null: unset, so it inherits); `inherited_mode` and `inherited_source` are what it would get if the project were unset. Needs PermissionRules: Read in the project.",
				Tags:        []string{"conversations"},
				Permission:  permissionRulesRead,
			}, c.GetProjectPermissionMode)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "set-project-permission-mode",
				Method:      http.MethodPut,
				Path:        server.ProjectPermissionModePath,
				Summary:     "Set a project's default permission mode",
				Description: "Body `{\"mode\": \"ask\" | \"accept_edits\" | \"auto\"}` (IMM-2581, IMM-2579, IMM-2928). Sessions created after this start in that mode (a session a project token creates always starts in ask); existing ones keep theirs (it is copied at create) and resume never reads it. It wins over the organization's and the install's default, and may be more permissive than the organization's: the right it needs is the one a person already needs to turn Auto on in the project. Audited (kind permission_mode, `project default: inherit -> auto`; the first write of a project's own default is always a change). Needs PermissionPrompts: Answer in the project, which is all that setting ask takes; accept_edits or auto also needs PermissionRules: Create (403 without either; a project token has neither).",
				Tags:        []string{"conversations"},
				Permission:  promptsAnswer,
			}, c.SetProjectPermissionMode)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "clear-project-permission-mode",
				Method:      http.MethodDelete,
				Path:        server.ProjectPermissionModePath,
				Summary:     "Clear a project's default permission mode (inherit)",
				Description: "Removes the project's own default so a new session takes its organization's, else the install's, else ask (IMM-2928). Answers the route's state as GET does, with `previous_mode` the project's own default before (inherit when it had none, which writes nothing). Audited when it changes (kind permission_mode, `project default: auto -> inherit`). Needs PermissionPrompts: Answer in the project and PermissionRules: Create, because the inherited mode may be auto (403 without either; a project token has neither).",
				Tags:        []string{"conversations"},
				Permission:  promptsAnswer,
			}, c.ClearProjectPermissionMode)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "answer-agent-question",
				Method:      http.MethodPost,
				Path:        server.ConversationQuestionPath,
				Summary:     "Answer the questions the conversation's agent is holding",
				Description: "The question must be pending in the live view (its question_requests). One answer per question, in order: options it offers (one unless multi_select), your own answer, or None of these / discuss. 422 when the answer does not fit the question; 409 when it is not pending: already answered, its agent ended or lost contact, or the conversation is not in flight here. The answer goes straight to the held question, not through the message queue. The question_asked and question_answered events keep the question and its answer in the conversation log.",
				Tags:        []string{"conversations"},
				Permission:  messagesCreate,
			}, c.AnswerQuestion)
		},
	} {
		if err := r(); err != nil {
			return err
		}
	}
	// Every route above under /conversations is served at /sessions too
	// (IMM-2661), the old ones deprecated.
	return c.RegisterSessionAliases(router)
}

// harnessKinds is how each harness kind starts, from cfg.
func harnessKinds(cfg settings.Config) map[string]server.LabHarness {
	return map[string]server.LabHarness{
		server.LabHarnessClaude: {Image: cfg.LabClaudeImage, Command: strings.Fields(cfg.LabClaudeCommand)},
	}
}

// registerProjectKubeAccess registers the read-only route that names a
// project's Kubernetes API subject (IMM-2763, ADR 0002 section 12), with the
// allow-list's read permission: every member, no project token role.
func registerProjectKubeAccess(router *server.Router, a *server.ProjectKubeAccessAPI) error {
	for _, x := range []struct {
		op server.Operation
		h  func(*server.Router, server.Operation) error
	}{
		{server.Operation{
			OperationID: "get-project-kube-access", Method: http.MethodGet, Path: server.ProjectKubeAccessPath,
			Summary:     "Read a project's Kubernetes API subject",
			Description: "Every session of the project runs as its ServiceAccount (proj-<project id> in the agents namespace) with a one-hour projected token and may reach the Kubernetes API server. This names the RBAC subject the owner binds roles to. There is no switch and Huddle grants the account nothing: until a role is bound it can do only what the cluster gives every authenticated service account: discovery, self-reviews, trust bundles and the sealed-secrets controller's service proxy. Needs ProjectEgress: Read in the project (every member); every token (project, organization and install) is refused.",
			Permission:  projectEgressRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.Get) }},
		{server.Operation{
			OperationID: "get-project-kubernetes", Method: http.MethodGet, Path: server.ProjectKubernetesPath,
			Summary:     "Read a project's Kubernetes grants",
			Description: "The project's ServiceAccount subject, whether launches carry the API server egress rule, and the RoleBindings and ClusterRoleBindings that give the account a role (namespace or whole cluster, role, binding, and whether ArgoCD manages the binding). Access is self-service: a namespace grants it by holding a RoleBinding to the subject in its own manifests, added by pull request, so Huddle detects and explains and writes no binding. roles_unknown is true when the bindings could not be read. Reads binding objects only, never a Secret. 404 for an unknown project. Needs ProjectEgress: Read in the project (every member); every token (project, organization and install) is refused.",
			Permission:  projectEgressRead,
		}, func(r *server.Router, op server.Operation) error { return server.Register(r, op, a.GetKubernetes) }},
	} {
		x.op.Tags = []string{"project-egress"}
		if err := x.h(router, x.op); err != nil {
			return err
		}
	}
	return nil
}
