// Package server implements the huddle-go HTTP API on go-web-base core's
// router (core v0.5.0, IMM-2286 and IMM-2287).
//
// Every route is registered on core's server.Router through Register or
// RegisterHandler, each declaring the permission a caller needs. Core refuses
// a route without one and builds the chi router and Huma API itself, so
// nothing here can add an unchecked route. What stays in this package is
// what core's own check cannot express: the Guard (guard.go, the project,
// organization and global chain with slugs, Own fallbacks, project tokens
// and blocked users), the bearer-token middleware (token.go) and
// the API prefix (NewRouter).
package server

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"

	coreserver "github.com/andrewmyhre/go-web-base/core/server"
	rolegraph "github.com/andrewmyhre/huddle/roles"
)

// APIPrefix is the versioned prefix the JSON API is served under. Routes
// carry it in their own paths, so the OpenAPI spec, the generated client
// and the real paths agree; the ingress routes on it without a rewrite.
// The browser redirects of the Google sign-in flow and /health are the
// only routes outside it.
const APIPrefix = "/api/v1"

// OpenAPIPath serves the generated OpenAPI 3.1 spec as JSON. It is Public:
// the spec describes the API, and every operation in it is still checked.
const OpenAPIPath = APIPrefix + "/openapi.json"

// The paths of the JSON API's operations, all under APIPrefix.
const (
	// MePath answers who is signed in.
	MePath = APIPrefix + "/me"
	// MeSettingsPath reads or patches the signed-in user's own settings
	// (IMM-2014).
	MeSettingsPath = MePath + "/settings"
	// AdminUsersPath lists every user for the global Admin (IMM-2256,
	// server/adminusers.go).
	AdminUsersPath = APIPrefix + "/admin/users"
	// AdminUserBlockPath blocks (POST) or unblocks (DELETE) one user.
	AdminUserBlockPath = AdminUsersPath + "/{subject}/block"
	// AdminTokensPath lists (GET) or creates (POST) install tokens for the
	// global Admin (IMM-2840, epic IMM-2836, server/installtokens.go).
	AdminTokensPath = APIPrefix + "/admin/tokens"
	// AdminTokenPath revokes one install token.
	AdminTokenPath = AdminTokensPath + "/{tokenID}"
	// AdminTokenRotatePath rotates one install token (IMM-2842).
	AdminTokenRotatePath = AdminTokenPath + "/rotate"
	// MeTokensPath lists and creates the signed-in user's personal API
	// tokens (IMM-2871).
	MeTokensPath = MePath + "/tokens"
	// MeTokenPath revokes one personal token.
	MeTokenPath = MeTokensPath + "/{tokenID}"
	// MeTokenRotatePath rotates one personal token.
	MeTokenRotatePath = MeTokenPath + "/rotate"
	// UsersPath resolves OIDC subjects to names, and to emails for an
	// admin in scope (IMM-2202, server/users.go).
	UsersPath = APIPrefix + "/users"
	// ProjectsPath lists and creates projects.
	ProjectsPath = APIPrefix + "/projects"
	// ProjectPath reads, changes or removes one project. Its routes are
	// project-scoped: they authorize in the project's own domain.
	ProjectPath = ProjectsPath + "/{" + ProjectIDParam + "}"
	// ProjectFilesPath lists a directory of a project's files (IMM-2426).
	// Project-scoped, like the routes below it.
	ProjectFilesPath = ProjectPath + "/files"
	// ProjectFileContentPath streams a file for viewing.
	ProjectFileContentPath = ProjectFilesPath + "/content"
	// ProjectFileDownloadPath streams a file as an attachment.
	ProjectFileDownloadPath = ProjectFilesPath + "/download"
	// The Conversation*Path constants below are the deprecated /conversations
	// alias paths (IMM-2661), served beside the /sessions family
	// (sessionsalias.go) until IMM-2666 removes them. They keep their names
	// because they name the old wire paths.
	//
	// ConversationsPath lists a project's sessions, or starts one. Its
	// routes, and those below, are project-scoped.
	ConversationsPath = ProjectPath + "/conversations"
	// ConversationPath reads one session.
	ConversationPath = ConversationsPath + "/{conversationID}"
	// ConversationMessagesPath sends a follow-up message.
	ConversationMessagesPath = ConversationPath + "/messages"
	// ConversationEventsPath pages through a session's events.
	ConversationEventsPath = ConversationPath + "/events"
	// ConversationEventsStreamPath streams a session's events as
	// server-sent events (IMM-2407). Under /events so it is the same
	// resource in another representation, and it cannot collide with
	// anything else there.
	ConversationEventsStreamPath = ConversationEventsPath + "/stream"
	// ConversationMessageProcessNextPath moves a queued message to the top
	// of the queue (IMM-2025).
	ConversationMessageProcessNextPath = ConversationMessagesPath + "/{n}/process-next"
	// ConversationMessageCancelPath cancels one queued message before it is
	// sent (IMM-2786).
	ConversationMessageCancelPath = ConversationMessagesPath + "/{n}/cancel"
	// ConversationMessageSendNowPath sends a queued message at once,
	// interrupting the running turn (IMM-2026).
	ConversationMessageSendNowPath = ConversationMessagesPath + "/{n}/send-now"
	// ConversationMessageRedirectPath moves a session, effective from
	// its next turn, to another provider and/or model (IMM-2027).
	ConversationMessageRedirectPath = ConversationMessagesPath + "/{n}/redirect"
	// ConversationCancelTurnPath cancels the running turn, keeping the
	// session (IMM-2452).
	ConversationCancelTurnPath = ConversationPath + "/cancel-turn"
	// ConversationAgentDismissPath retires a finished sub-agent from the
	// session's live agent tree (IMM-2625).
	ConversationAgentDismissPath = ConversationPath + "/agents/{agentID}/dismiss"
	// ConversationCompactPath compacts the session's context now
	// (IMM-2455).
	ConversationCompactPath = ConversationPath + "/compact"
	// ConversationStopPath stops a session, keeping it.
	ConversationStopPath = ConversationPath + "/stop"
	// ConversationResumePath reopens a stopped session (IMM-2552).
	ConversationResumePath = ConversationPath + "/resume"
	// ConversationDismissPath moves a failed or interrupted session out
	// of the active list (IMM-2618).
	ConversationDismissPath = ConversationPath + "/dismiss"
	// ConversationSubscriptionSharePath lets the owner of a conversation on
	// their Claude subscription opt other participants in (PUT) or out
	// (DELETE) of messaging it (IMM-2958).
	ConversationSubscriptionSharePath = ConversationPath + "/subscription-share"
	// ConversationPermissionPath answers a permission prompt (IMM-2011).
	ConversationPermissionPath = ConversationPath + "/permissions/{requestID}"
	// ConversationAlwaysAllowPath answers a permission prompt with an allow
	// and stores a project rule for it (IMM-2417).
	ConversationAlwaysAllowPath = ConversationPermissionPath + "/always-allow"
	// ConversationPermissionModePath sets a session's permission mode,
	// Ask or Auto (IMM-2581).
	ConversationPermissionModePath = ConversationPath + "/permission-mode"
	// ConversationParticipantsPath lists a session's participants and invites
	// one (IMM-2606).
	ConversationParticipantsPath = ConversationPath + "/participants"
	// ConversationParticipantJoinPath, ...DismissPath and ...LeavePath are
	// the caller's own answers to an invitation, and leaving.
	ConversationParticipantJoinPath    = ConversationParticipantsPath + "/join"
	ConversationParticipantDismissPath = ConversationParticipantsPath + "/dismiss"
	ConversationParticipantLeavePath   = ConversationParticipantsPath + "/leave"
	// ConversationParticipantPath removes a participant or cancels an
	// invitation.
	ConversationParticipantPath = ConversationParticipantsPath + "/{userID}"
	// ProjectLeavePath removes the caller's own bindings in the project
	// (IMM-2764).
	ProjectLeavePath = ProjectPath + "/bindings/me"
	// ProjectMembersPath lists the people who can be invited to a session of
	// the project (IMM-2607).
	ProjectMembersPath = ProjectPath + "/members"
	// SessionInvitationsPath lists the caller's open invitations to sessions.
	SessionInvitationsPath = APIPrefix + "/session-invitations"
	// ConversationQuestionPath answers an agent's question (IMM-2015).
	ConversationQuestionPath = ConversationPath + "/questions/{requestID}"
	// ProjectProvidersPath lists the providers and models a session in
	// the project may use, with its default (IMM-2180). Project-scoped.
	ProjectProvidersPath = ProjectPath + "/providers"
	// ProjectTokensPath lists a project's tokens, or creates one (IMM-2150).
	// Project-scoped, like the routes above.
	ProjectTokensPath = ProjectPath + "/tokens"
	// ProjectTokenPath revokes one project token.
	ProjectTokenPath = ProjectTokensPath + "/{tokenID}"
	// ProjectTokenRotatePath rotates one project token (IMM-2842).
	ProjectTokenRotatePath = ProjectTokenPath + "/rotate"
	// ProjectPermissionRulesPath lists a project's always-allow rules
	// (IMM-2417). Project-scoped.
	ProjectPermissionRulesPath = ProjectPath + "/permission-rules"
	// ProjectPermissionRulePath deletes one of them.
	ProjectPermissionRulePath = ProjectPermissionRulesPath + "/{ruleID}"
	// ProjectPermissionModePath reads and sets the permission mode a new
	// session of the project starts in (IMM-2581).
	ProjectPermissionModePath = ProjectPath + "/permission-mode"
	// ProjectSecretsPath lists a project's secrets by name (IMM-2461), and
	// ProjectSecretPath sets or deletes one. No route reads a value.
	ProjectSecretsPath = ProjectPath + "/secrets"
	ProjectSecretPath  = ProjectSecretsPath + "/{name}"
	// ProjectMCPServersPath lists (GET) and registers (POST) a project's
	// remote MCP servers, and ProjectMCPServerPath reads, edits and removes
	// one (IMM-2673). No route returns a token or a client secret.
	ProjectMCPServersPath = ProjectPath + "/mcp-servers"
	ProjectMCPServerPath  = ProjectMCPServersPath + "/{serverID}"
	// ProjectSkillsPath lists (GET) and uploads (POST) a project's skills,
	// ProjectSkillPath reads and removes one and ProjectSkillBundlePath
	// downloads (GET) or replaces (PUT) its bundle (IMM-2877).
	ProjectSkillsPath      = ProjectPath + "/skills"
	ProjectSkillPath       = ProjectSkillsPath + "/{skillID}"
	ProjectSkillBundlePath = ProjectSkillPath + "/bundle"
	// ProjectProfilesPath lists (GET) and creates (POST) a project's named
	// sub-agent profiles, ProjectProfilePath reads, replaces (PUT) and removes
	// one (IMM-2891).
	ProjectProfilesPath = ProjectPath + "/profiles"
	ProjectProfilePath  = ProjectProfilesPath + "/{profileID}"
	// ProjectHuddleMailPath is a project's Huddle Mail opt-in (IMM-2755); a literal segment beside {serverID}.
	ProjectHuddleMailPath = ProjectMCPServersPath + "/huddle-mail"
	// ProjectEgressDiscoveredPath lists the namespaces and Services a
	// project's egress allow-list could name (IMM-2462).
	ProjectEgressDiscoveredPath = ProjectPath + "/egress/discovered"
	// ProjectEgressPath lists and adds to a project's egress allow-list
	// (IMM-2464), and ProjectEgressEntryPath removes one entry.
	ProjectEgressPath      = ProjectPath + "/egress"
	ProjectEgressEntryPath = ProjectEgressPath + "/{entryID}"
	// AdminEgressFloorPath lists the floor namespaces a grant could name,
	// AdminProjectEgressGrantsPath lists and adds a project's floor grants and
	// AdminProjectEgressGrantPath removes one (IMM-2914). The global Admin's
	// alone: the project's own egress routes never grant the floor.
	AdminEgressFloorPath         = APIPrefix + "/admin/egress/floor"
	AdminProjectEgressGrantsPath = APIPrefix + "/admin/projects/{targetProjectID}/egress-grants"
	AdminProjectEgressGrantPath  = AdminProjectEgressGrantsPath + "/{entryID}"
	// AdminVolumeStorageClassesPath lists (GET) the cluster's StorageClasses
	// with whether the platform admits each for project volumes (IMM-3146).
	AdminVolumeStorageClassesPath = APIPrefix + "/admin/integrations/volumes/storage-classes"
	// AdminProjectsPath lists every project, for the Admin's picker (IMM-2930).
	AdminProjectsPath = APIPrefix + "/admin/projects"
	// ProjectInstructionsPath reads (GET) and replaces (PUT) a project's agent
	// instructions (IMM-2566).
	ProjectInstructionsPath = ProjectPath + "/instructions"
	// ProjectInternetEgressPath reads, turns on (POST) and turns off
	// (DELETE) a project's internet egress (IMM-2486). The literal segment
	// wins over ProjectEgressEntryPath's {entryID}.
	ProjectInternetEgressPath = ProjectEgressPath + "/internet"
	// ProjectKubeAccessPath reads (GET) the RBAC subject of a project's
	// sessions, the ServiceAccount to bind roles to (IMM-2763).
	ProjectKubeAccessPath = ProjectPath + "/kube-access"
	// ProjectKubernetesPath reads (GET) a project's Kubernetes grants: its
	// subject and the bindings that give it roles (IMM-2964).
	ProjectKubernetesPath = ProjectPath + "/kubernetes"
	// ProjectImagesPath lists the images a project allows and allows one,
	// ProjectImagePath removes one, ProjectImagesCatalogPath lists the
	// catalog for the project's picker and ProjectImageDefaultPath sets the
	// default (IMM-2482).
	ProjectImagesPath        = ProjectPath + "/images"
	ProjectImagePath         = ProjectImagesPath + "/{imageID}"
	ProjectImagesCatalogPath = ProjectImagesPath + "/catalog"
	ProjectImageDefaultPath  = ProjectImagesPath + "/default"
	// AdminImagesPath lists and adds to the harness image catalog,
	// AdminImagePath edits and deletes one, and AdminImageAuditEventsPath
	// lists the catalog's changes (IMM-2482). Global routes.
	AdminImagesPath           = APIPrefix + "/admin/images"
	AdminImagePath            = AdminImagesPath + "/{imageID}"
	AdminImageAuditEventsPath = AdminImagesPath + "/audit-events"
	// AdminImageUpdateToLatestPath moves one image to its tag's current
	// digest (IMM-3109).
	AdminImageUpdateToLatestPath = AdminImagePath + "/update-to-latest"
	// AdminProvidersPath lists and adds the install-wide providers,
	// AdminProviderPath edits and deletes one and AdminProviderModelsPath
	// lists its models (IMM-2727). Global routes, outside /orgs/{orgID}.
	AdminProvidersPath = APIPrefix + "/admin/providers"
	AdminProviderPath  = AdminProvidersPath + "/{providerID}"
	// AdminProviderDefaultPath reads and sets the install-wide default
	// provider and model (IMM-2728).
	AdminProviderDefaultPath = APIPrefix + "/admin/provider-default"
	AdminProviderModelsPath  = AdminProviderPath + "/models"
	// AdminResourceCeilingPath reads and sets the most a profile or workflow
	// step may raise a pod's resources to (IMM-3094).
	AdminResourceCeilingPath = APIPrefix + "/admin/resource-ceiling"
	// ProjectAuditEventsPath lists the changes to a project's secrets and
	// egress (IMM-2461).
	ProjectAuditEventsPath = ProjectPath + "/audit-events"
	// ActivityPath lists the sessions of every project, for the admin
	// Activity dashboard (IMM-2153). A global route.
	ActivityPath = APIPrefix + "/activity"
	// RequestsPath lists the request queue (IMM-2024): the messages queued or
	// in progress, across the projects the caller reads or owns requests in.
	// A global route.
	RequestsPath = APIPrefix + "/requests"
	// ActivityCountsPath is the Admin's per-organization counts (IMM-2252).
	ActivityCountsPath = APIPrefix + "/activity/counts"
	// The install tier's MCP servers (IMM-2742), the global Admin's, and their
	// sign-in routes.
	AdminMCPServersPath = APIPrefix + "/admin/mcp-servers"
	AdminMCPServerPath  = AdminMCPServersPath + "/{serverID}"
	// The install tier's skills (IMM-2877), the global Admin's.
	AdminSkillsPath      = APIPrefix + "/admin/skills"
	AdminSkillPath       = AdminSkillsPath + "/{skillID}"
	AdminSkillBundlePath = AdminSkillPath + "/bundle"
	// The install tier's profiles (IMM-2891), the global Admin's.
	AdminProfilesPath = APIPrefix + "/admin/profiles"
	AdminProfilePath  = AdminProfilesPath + "/{profileID}"
	// The Admin's directory of organizations, projects and sessions and the
	// people in each (IMM-2931). Its own prefix, so the picker's
	// GET /admin/projects and the operator list GET /admin/organizations
	// keep their answers. The targets are named target*ID, not {orgID} or
	// {projectID}: those must be scoped to the organization or project.
	AdminDirectoryPath                    = APIPrefix + "/admin/directory"
	AdminDirectoryOrganizationsPath       = AdminDirectoryPath + "/organizations"
	AdminDirectoryOrgMembersPath          = AdminDirectoryOrganizationsPath + "/{targetOrganizationID}/members"
	AdminDirectoryProjectsPath            = AdminDirectoryPath + "/projects"
	AdminDirectoryProjectMembersPath      = AdminDirectoryProjectsPath + "/{targetProjectID}/members"
	AdminDirectorySessionsPath            = AdminDirectoryPath + "/sessions"
	AdminDirectorySessionParticipantsPath = AdminDirectorySessionsPath + "/{targetSessionID}/participants"
	// AdminOrganizationsPath is the Admin's list of every organization with
	// counts (IMM-2255).
	AdminOrganizationsPath = APIPrefix + "/admin/organizations"
	// OrganizationsPath lists and creates organizations (IMM-2184).
	OrganizationsPath = APIPrefix + "/orgs"
	// OrganizationPath reads, renames or removes one organization. Its
	// routes are organization-scoped: they authorize in the organization's
	// domain.
	OrganizationPath = OrganizationsPath + "/{" + OrganizationIDParam + "}"
	// OrganizationTokensPath lists an organization's own API tokens, or
	// creates one (IMM-2839). OrganizationTokenPath names one, to revoke it.
	OrganizationTokensPath = OrganizationPath + "/tokens"
	OrganizationTokenPath  = OrganizationTokensPath + "/{tokenID}"
	// OrganizationTokenRotatePath rotates one organization token (IMM-2842).
	OrganizationTokenRotatePath = OrganizationTokenPath + "/rotate"
	// OrganizationInstructionsPath reads (GET) and replaces (PUT) an
	// organization's agent instructions (IMM-2567).
	OrganizationInstructionsPath = OrganizationPath + "/instructions"
	// OrganizationEmailPath reads (GET) and replaces (PUT) an organization's
	// email backend (IMM-2753); OrganizationEmailTestPath (POST) sends the
	// caller a test message through it.
	OrganizationEmailPath     = OrganizationPath + "/email"
	OrganizationEmailTestPath = OrganizationEmailPath + "/test"
	// OrganizationIntegrationsPath lists an organization's integrations
	// (IMM-2995, ADR 0004); OrganizationIntegrationPath reads (GET), installs
	// or replaces (PUT) and removes (DELETE) the one of a kind.
	OrganizationIntegrationsPath = OrganizationPath + "/integrations"
	OrganizationIntegrationPath  = OrganizationIntegrationsPath + "/{kind}"
	// OrganizationIntegrationKindsPath lists the integration kinds this
	// build can install, with their levels, per-level JSON Schemas and
	// requirements (IMM-2999, IMM-3025).
	OrganizationIntegrationKindsPath = OrganizationIntegrationsPath + "/kinds"
	// ProjectIntegrationsPath lists (GET) a project's integration links and
	// creates (POST) one; ProjectIntegrationLinkPath removes (DELETE) one;
	// ProjectIntegrationCandidatesPath lists what a kind offers to link
	// (IMM-2999, ADR 0004 section 3.4).
	ProjectIntegrationsPath          = ProjectPath + "/integrations"
	ProjectIntegrationLinkPath       = ProjectIntegrationsPath + "/links/{linkID}"
	ProjectIntegrationCandidatesPath = ProjectIntegrationsPath + "/candidates/{kind}"
	// ProjectIntegrationConfigPath reads (GET), saves (PUT) and removes
	// (DELETE) a project's own config for an integration kind (IMM-3025).
	ProjectIntegrationConfigPath = ProjectIntegrationsPath + "/config/{kind}"
	// ProjectVolumeClassesPath lists (GET) the storage classes a project may
	// pick for a volume (IMM-3031).
	ProjectVolumeClassesPath = ProjectIntegrationsPath + "/volumes/classes"
	// ProjectStoragePath lists (GET) a project's claims with their class, size,
	// phase, node pin and the pods that mount them (IMM-3153); SessionStoragePath
	// is the same for one session, led by its repository claim.
	ProjectStoragePath = ProjectPath + "/storage"
	SessionStoragePath = SessionPath + "/storage"
	// OrganizationProvidersPath lists and creates the organization's model
	// providers (IMM-2242).
	// The organization's MCP servers (IMM-2742) and their sign-in routes.
	OrganizationMCPServersPath = OrganizationPath + "/mcp-servers"
	OrganizationMCPServerPath  = OrganizationMCPServersPath + "/{serverID}"
	// An organization's skills (IMM-2877).
	OrganizationSkillsPath      = OrganizationPath + "/skills"
	OrganizationSkillPath       = OrganizationSkillsPath + "/{skillID}"
	OrganizationSkillBundlePath = OrganizationSkillPath + "/bundle"
	OrganizationProvidersPath   = OrganizationPath + "/providers"
	// An organization's profiles (IMM-2891).
	OrganizationProfilesPath = OrganizationPath + "/profiles"
	OrganizationProfilePath  = OrganizationProfilesPath + "/{profileID}"
	// An organization's workflows (IMM-2028).
	OrganizationWorkflowsPath = OrganizationPath + "/workflows"
	OrganizationWorkflowPath  = OrganizationWorkflowsPath + "/{workflowID}"
	// A workflow as a YAML file (IMM-3082).
	OrganizationWorkflowImportPath = OrganizationWorkflowsPath + "/import"
	WorkflowExportPath             = OrganizationWorkflowPath + "/export"
	// A project's runs of its organization's workflows (IMM-3034).
	ProjectWorkflowsPath         = ProjectPath + "/workflows"
	ProjectWorkflowRunsPath      = ProjectPath + "/workflow-runs"
	ProjectWorkflowRunPath       = ProjectWorkflowRunsPath + "/{runID}"
	ProjectWorkflowRunCancelPath = ProjectWorkflowRunPath + "/cancel"
	// ProjectWorkflowGateAnswerPath answers an approval gate (IMM-3179).
	ProjectWorkflowGateAnswerPath = ProjectWorkflowRunPath + "/steps/{executionID}/answer"
	// A workflow's steps (IMM-2029).
	// The skill and profile names a step may use (IMM-3107).
	WorkflowStepOptionsPath = OrganizationPath + "/workflow-step-options"
	WorkflowStepsPath       = OrganizationWorkflowPath + "/steps"
	WorkflowStepPath        = WorkflowStepsPath + "/{stepID}"
	// The links between a workflow's steps (IMM-2030).
	WorkflowLinksPath = OrganizationWorkflowPath + "/links"
	WorkflowLinkPath  = WorkflowLinksPath + "/{linkID}"
	// The visual groups of a workflow's steps (IMM-3170).
	WorkflowGroupsPath = OrganizationWorkflowPath + "/groups"
	WorkflowGroupPath  = WorkflowGroupsPath + "/{groupID}"
	// OrganizationProviderPath changes or removes one of them.
	OrganizationProviderPath = OrganizationProvidersPath + "/{providerID}"
	// OrganizationProviderDefaultPath reads and sets the organization's
	// default provider and model (IMM-2730).
	OrganizationProviderDefaultPath = OrganizationPath + "/provider-default"
	// OrganizationInheritedProvidersPath lists the install providers the
	// organization inherits (IMM-2731).
	OrganizationInheritedProvidersPath = OrganizationPath + "/inherited-providers"
	// OrganizationProviderModelsPath lists the models a provider offers.
	OrganizationProviderModelsPath = OrganizationProviderPath + "/models"
	// OrganizationProjectsPath creates a project in the organization.
	OrganizationProjectsPath = OrganizationPath + "/projects"
	// OrganizationBindingsPath lists, makes and removes the role bindings
	// in the organization and its projects.
	OrganizationBindingsPath = OrganizationPath + "/bindings"
	// OrganizationInvitationsPath lists and makes the invitations by email
	// to an organization or one of its projects (IMM-2248), and
	// OrganizationInvitationPath revokes one.
	OrganizationInvitationsPath = OrganizationPath + "/invitations"
	OrganizationInvitationPath  = OrganizationInvitationsPath + "/{invitationID}"
	// OrganizationInvitationResendPath sends an invitation's email again (IMM-2690).
	OrganizationInvitationResendPath = OrganizationInvitationPath + "/resend"
)

func init() {
	// Huma echoes the offending request value back in every validation
	// error (ErrorDetail.Value), and for an unexpected property that value
	// is the whole request body. A request body can carry a secret (a
	// provider credential), so no error this API writes echoes a value:
	// the message and location are kept, the value is dropped. The client
	// already has what it sent. Core does not do this, and huma.NewError is
	// process-wide, so it is set here.
	newError := huma.NewError
	huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
		se := newError(status, msg, errs...)
		if m, ok := se.(*huma.ErrorModel); ok {
			for _, d := range m.Errors {
				if d != nil {
					d.Value = nil
				}
			}
		}
		return se
	}
}

// Access is what decides who may call a route: the Guard, and the
// middleware that resolves a project token (token.go) and keeps the served
// OpenAPI document exact (specpatch.go). Build it with NewAccess and the
// With* methods, which read like a chained router builder; each may be left
// out, and a missing one switches that feature off. App code hands Guard and
// Middleware to core's app.Options, and Router (NewRouter) carries one for
// the tests that build a router by hand.
type Access struct {
	g      *guard
	tokens TokenStore
	now    func() time.Time
}

// NewAccess returns an Access that refuses every non-Public route until
// WithAuth gives it an authorizer. Without WithTokens a bearer token is
// refused with 401, without WithProjectSlugs, WithProjectOrganizations or
// WithOrganizationSlugs only ids name a project or organization, and without
// WithBlocked nobody is refused for being blocked.
func NewAccess() *Access {
	return &Access{g: &guard{log: zap.NewNop()}, now: time.Now}
}

// Guard is the per-route check core calls (app.Options.Guard). It reads the
// Access as configured when a request arrives, so the With* calls may come
// after it is handed over.
func (a *Access) Guard() coreserver.Guard { return a.g }

// Middleware is what core runs on every request after its own session
// middleware (app.Options.Middleware): the bearer-token resolution, the
// spec patch and the redaction of view tokens from the path (IMM-2685). The stores are
// late-bound: they are read per request, so the With* calls that set them may
// come after this is handed over.
func (a *Access) Middleware() []func(http.Handler) http.Handler {
	return []func(http.Handler) http.Handler{
		func(next http.Handler) http.Handler { return bearerMiddleware(a.tokens, a.now, a.g.log)(next) },
		func(next http.Handler) http.Handler { return specPatch(OpenAPIPath, a.g.log)(next) },
		viewTokenRedaction(),
		skillUploadLimit(),
	}
}

// WithAuth sets the authorizer that decides role permissions. Core's own
// authorizer is not used: the Guard decides every route.
func (a *Access) WithAuth(authorizer Authorizer) *Access {
	a.g.authorizer = authorizer
	return a
}

// WithTokens lets project tokens (IMM-2149) authenticate: tokens resolves
// `Authorization: Bearer hgo_...` and roles decides what the token's role
// grants. A tokens without roles refuses every token, and Validate refuses
// it at startup.
func (a *Access) WithTokens(tokens TokenStore, roles RoleAuthorizer) *Access {
	a.tokens = tokens
	a.g.roles = roles
	return a
}

// WithProjectSlugs lets every project route name its project by slug as well
// as by id (IMM-2179).
func (a *Access) WithProjectSlugs(slugs ProjectSlugs) *Access {
	a.g.slugs = slugs
	return a
}

// WithProjectOrganizations lets a binding in an organization's domain apply
// in that organization's projects (IMM-2183).
func (a *Access) WithProjectOrganizations(orgs ProjectOrganizations) *Access {
	a.g.orgs = orgs
	return a
}

// WithOrganizationSlugs lets every organization route name its organization
// by slug as well as by id (IMM-2184).
func (a *Access) WithOrganizationSlugs(orgSlugs OrganizationSlugs) *Access {
	a.g.orgSlugs = orgSlugs
	return a
}

// WithBlocked makes the Guard refuse a live session or token of a blocked
// user, 403, on every route that is not Public (IMM-2256).
func (a *Access) WithBlocked(b BlockedChecker) *Access {
	a.g.blocked = b
	return a
}

// WithLog is where the Guard writes its rbac lines and the bearer middleware
// its refusals. Unset logs nothing.
func (a *Access) WithLog(log *zap.Logger) *Access {
	if log != nil {
		a.g.log = log
	}
	return a
}

// WithClock sets the clock token expiry is judged by; unset is time.Now.
func (a *Access) WithClock(now func() time.Time) *Access {
	if now != nil {
		a.now = now
	}
	return a
}

// Validate refuses an Access that could not authorize what it accepts: a
// token store with no roles to decide what a token's role grants. Without
// roles the guard would refuse every token, which is safe but never what was
// meant, so startup refuses it rather than serve a server whose tokens
// silently do nothing.
func (a *Access) Validate() error {
	if a.tokens != nil && a.g.roles == nil {
		return fmt.Errorf("project tokens: %w", ErrNoAuth)
	}
	return nil
}

// Router is core's router with an Access, for the routes huddle-go registers
// (Register, RegisterHandler). Core's methods (Build, Routes) are promoted.
// Under app.NewRootCmd core builds the router and Adopt wraps it; NewRouter
// builds one by hand, for tests.
type Router struct {
	*coreserver.Router
	*Access
	// registered is every Operation Register added, in order, for the
	// /sessions aliases (RegisterSessionAliases, IMM-2661).
	registered []Operation
}

// RouteInfo describes a registered route.
type RouteInfo = coreserver.RouteInfo

// MetadataPermission is the huma.Operation Metadata key core stores an
// operation's declared Permission under.
const MetadataPermission = coreserver.MetadataPermission

// Operation describes one API operation. It is core's Operation plus
// DefaultStatus, which core v0.5.0 lacks: Register applies it to the
// response at runtime and restores it in the served OpenAPI document
// (specpatch.go).
type Operation struct {
	OperationID string
	Method      string
	Path        string
	Summary     string
	Description string
	Tags        []string
	Permission  Permission
	// DefaultStatus is the success status, e.g. 201 for a create. Zero
	// leaves Huma's default: 200, or 204 for a response without a body.
	DefaultStatus int
	// EventStream marks a route that answers text/event-stream (IMM-2407):
	// the served OpenAPI document gets that content type on its 200, which
	// Huma leaves out for a streamed body (specpatch.go).
	EventStream bool
	// FileBody marks a route whose request body is a raw file streamed to
	// the files broker (IMM-2427) and whose success answer is a
	// ProjectFileEntry. Huma is given no body for it (it would buffer it),
	// so the served OpenAPI document gets the body and the answers from
	// specpatch.go.
	FileBody bool
}

func (o Operation) core() coreserver.Operation {
	return coreserver.Operation{
		OperationID: o.OperationID, Method: o.Method, Path: o.Path, Summary: o.Summary,
		Description: o.Description, Tags: o.Tags, Permission: o.Permission,
	}
}

// operationStatuses and operationPaths record what Register was given, keyed
// by operation id, for the spec patch. Operation ids are unique across the
// API (core refuses a duplicate), and registering the same operation on a
// second router (a test, the openapi command) stores the same values.
var (
	operationStatuses sync.Map // operation id -> int
	operationPaths    sync.Map // operation id -> path
	operationStreams  sync.Map // operation id -> true, for an EventStream route
	operationFiles    sync.Map // operation id -> true, for a FileBody route
)

// Register adds an operation, served by handler, to r through core's
// Register. It also refuses a scoped permission whose path parameters do
// not match (checkScopes), which core does not check.
func Register[I, O any](r *Router, op Operation, handler func(context.Context, *I) (*O, error)) error {
	if err := checkScopes(op.Method, op.Path, op.Permission); err != nil {
		return err
	}
	if handler == nil {
		return fmt.Errorf("route %s %s: missing handler", op.Method, op.Path)
	}
	out := reflect.TypeOf((*O)(nil)).Elem()
	f, hasStatus := out.FieldByName("Status")
	if hasStatus && f.Type.Kind() != reflect.Int {
		return fmt.Errorf("route %s %s: Status on %s must be an int", op.Method, op.Path, out)
	}
	if op.DefaultStatus != 0 && !hasStatus {
		return fmt.Errorf("route %s %s: DefaultStatus needs an int Status field on %s", op.Method, op.Path, out)
	}
	if hasStatus {
		// Huma writes an output's Status field as it is, so a handler that
		// leaves it zero would write status 0. Fill in what Huma would have
		// defaulted to: DefaultStatus, else 200, or 204 without a body.
		status := op.DefaultStatus
		if status == 0 {
			status = http.StatusOK
			if _, ok := out.FieldByName("Body"); !ok {
				status = http.StatusNoContent
			}
		}
		handler = withStatus(status, handler)
	}
	if op.DefaultStatus != 0 {
		operationStatuses.Store(op.OperationID, op.DefaultStatus)
	}
	operationPaths.Store(op.OperationID, op.Path)
	r.registered = append(r.registered, op)
	if op.EventStream {
		operationStreams.Store(op.OperationID, true)
	}
	if op.FileBody {
		operationFiles.Store(op.OperationID, true)
	}
	return coreserver.Register(r.Router, op.core(), handler)
}

// withStatus sets the response's Status to status when the handler left it
// zero, which is what DefaultStatus does in Huma.
func withStatus[I, O any](status int, h func(context.Context, *I) (*O, error)) func(context.Context, *I) (*O, error) {
	return func(ctx context.Context, in *I) (*O, error) {
		out, err := h(ctx, in)
		if err == nil && out != nil {
			if f := reflect.ValueOf(out).Elem().FieldByName("Status"); f.IsValid() && f.Int() == 0 {
				f.SetInt(int64(status))
			}
		}
		return out, err
	}
}

// RegisterHandler adds a plain http.Handler route through core's
// RegisterHandler, for routes that are not Huma operations (the Google
// sign-in redirects).
func RegisterHandler(r *Router, op Operation, h http.Handler) error {
	if err := checkScopes(op.Method, op.Path, op.Permission); err != nil {
		return err
	}
	return coreserver.RegisterHandler(r.Router, op.core(), h)
}

// Adopt wraps a router core built, so the routes huddle-go registers go
// through Register. The router already holds a's Guard and Middleware, which
// app.Options handed to core.
func Adopt(r *coreserver.Router, a *Access) *Router {
	return &Router{Router: r, Access: a}
}

// NewRouter returns core's router set up for huddle-go, built by hand rather
// than by app.NewRootCmd: the OpenAPI document at OpenAPIPath (/api/v1), the
// Access's Guard deciding every route, and its middleware after core's
// session middleware. The With* methods below say what the Guard and the
// middleware read, as on Access. The session cookie is huddle_session, whose
// record core reads as huddle-go's own sign-in writes it.
func NewRouter(title, version string) *Router {
	a := NewAccess()
	core := coreserver.NewRouter(title, version).
		WithOpenAPIPath(OpenAPIPath).
		WithResources(resourceRegistry()).
		WithGuard(a.Guard()).
		WithMiddleware(a.Middleware()...)
	return Adopt(core, a)
}

// WithAuth sets the session store core resolves the session cookie against
// and the authorizer that decides role permissions.
func (r *Router) WithAuth(sessions SessionStore, authorizer Authorizer) *Router {
	r.Access.WithAuth(authorizer)
	if sessions != nil {
		r.Router = r.Router.WithAuth(sessions, nil, SessionCookie)
	}
	return r
}

// WithTokens is Access.WithTokens.
func (r *Router) WithTokens(tokens TokenStore, roles RoleAuthorizer) *Router {
	r.Access.WithTokens(tokens, roles)
	return r
}

// WithProjectSlugs is Access.WithProjectSlugs.
func (r *Router) WithProjectSlugs(slugs ProjectSlugs) *Router {
	r.Access.WithProjectSlugs(slugs)
	return r
}

// WithProjectOrganizations is Access.WithProjectOrganizations.
func (r *Router) WithProjectOrganizations(orgs ProjectOrganizations) *Router {
	r.Access.WithProjectOrganizations(orgs)
	return r
}

// WithOrganizationSlugs is Access.WithOrganizationSlugs.
func (r *Router) WithOrganizationSlugs(orgSlugs OrganizationSlugs) *Router {
	r.Access.WithOrganizationSlugs(orgSlugs)
	return r
}

// WithBlocked is Access.WithBlocked.
func (r *Router) WithBlocked(b BlockedChecker) *Router {
	r.Access.WithBlocked(b)
	return r
}

// WithLog is Access.WithLog.
func (r *Router) WithLog(log *zap.Logger) *Router {
	r.Access.WithLog(log)
	return r
}

// WithClock is Access.WithClock.
func (r *Router) WithClock(now func() time.Time) *Router {
	r.Access.WithClock(now)
	return r
}

// resourceRegistry is core's registry holding roles.Resources(), the one
// place the resources and their extra verbs are defined (IMM-2284).
func resourceRegistry() *coreserver.Resources {
	rs := coreserver.NewResources()
	for _, def := range rolegraph.Resources() {
		if err := rs.Register(def); err != nil {
			panic(fmt.Sprintf("roles.Resources: %v", err)) // a programming error: the list is static
		}
	}
	return rs
}
