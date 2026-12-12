package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/agentdocs"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/volumes"
)

// The session endpoints (IMM-2107) serve sessionRunner over HTTP.
// Every route here but Activity (server/activity.go, Authenticated and
// filtered to the projects the caller reads, IMM-2251) is project-scoped
// ({projectID} in the path), so the guard checks its permission in that
// project's domain, and a session is
// only ever found through the project that owns it: an id from another
// project answers 404, the same as one that does not exist.

// sessionQueries is the storage the session API reads and
// writes. *sqlc.Queries satisfies it; a test uses a fake.
type sessionQueries interface {
	sessionStore
	// IMM-2606, sessionparticipants.go.
	participantQueries
	// IMM-2581, permissionmode.go.
	SetSessionPermissionMode(ctx context.Context, arg sqlc.SetSessionPermissionModeParams) (sqlc.SetSessionPermissionModeRow, error)
	InheritPermissionMode(ctx context.Context, arg sqlc.InheritPermissionModeParams) error
	GetPermissionModeDefaults(ctx context.Context, projectID pgtype.UUID) (sqlc.GetPermissionModeDefaultsRow, error)
	GetProjectPermissionMode(ctx context.Context, projectID pgtype.UUID) (sqlc.ProjectPermissionMode, error)
	SetProjectPermissionMode(ctx context.Context, arg sqlc.SetProjectPermissionModeParams) (sqlc.SetProjectPermissionModeRow, error)
	DeleteProjectPermissionMode(ctx context.Context, arg sqlc.DeleteProjectPermissionModeParams) (string, error)
	// IMM-2883, resume: the launch profile CreateChildSession stored for a dispatched child,
	// as resolved at its dispatch (IMM-2892).
	GetSessionProfile(ctx context.Context, sessionID pgtype.UUID) (sqlc.SessionProfile, error)
	// IMM-3094, sessionprofile.go: the pod limits a profiled or step session was launched with.
	GetSessionResources(ctx context.Context, sessionID pgtype.UUID) (sqlc.SessionResource, error)
	PutSessionResources(ctx context.Context, arg sqlc.PutSessionResourcesParams) error
	// IMM-2892, sessionprofile.go: a project's effective profiles, to resolve the name a dispatch asked for.
	ListEffectiveProfiles(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListEffectiveProfilesRow, error)
	// IMM-2610, sessionrename.go.
	RenameSession(ctx context.Context, arg sqlc.RenameSessionParams) (sqlc.RenameSessionRow, error)
	CreateSession(ctx context.Context, arg sqlc.CreateSessionParams) (sqlc.Session, error)
	// IMM-2653, sessiondispatch.go: a child started by dispatch.
	CreateChildSession(ctx context.Context, arg sqlc.CreateChildSessionParams) (sqlc.CreateChildSessionRow, error)
	// IMM-2652, activity.go: the parent links of a page of the listing.
	ListSessionChildren(ctx context.Context, id pgtype.UUID) ([]sqlc.Session, error)
	// IMM-3115, sessionchildsweep.go: when each ended child ended, and the
	// ended children past the retention the sweep deletes.
	ListSessionChildEnds(ctx context.Context, id pgtype.UUID) ([]sqlc.SessionEnd, error)
	ListExpiredChildSessions(ctx context.Context, arg sqlc.ListExpiredChildSessionsParams) ([]sqlc.ListExpiredChildSessionsRow, error)
	MarkSessionResultUndelivered(ctx context.Context, id pgtype.UUID) error
	CountUnendedSessionDescendants(ctx context.Context, id pgtype.UUID) (int64, error)
	ListSessionParentLinks(ctx context.Context, ids []pgtype.UUID) ([]sqlc.ListSessionParentLinksRow, error)
	// IMM-2952, sessionbranch.go: the branch of each session of a page.
	ListSessionBranches(ctx context.Context, ids []pgtype.UUID) ([]sqlc.ListSessionBranchesRow, error)
	// IMM-2954, sessionpullrequest.go: the pull request to show for each session of a page.
	ListSessionPullRequests(ctx context.Context, ids []pgtype.UUID) ([]sqlc.ListSessionPullRequestsRow, error)
	// IMM-3173, sessionworkflowrun.go: the workflow run each session of a page is a step of.
	ListSessionWorkflowRuns(ctx context.Context, ids []pgtype.UUID) ([]sqlc.ListSessionWorkflowRunsRow, error)
	// IMM-2899: how many sessions each parent dispatched, for summary.sub_agents.
	CountSessionChildren(ctx context.Context, ids []pgtype.UUID) ([]sqlc.CountSessionChildrenRow, error)
	GetSession(ctx context.Context, id pgtype.UUID) (sqlc.Session, error)
	ListSessionsByProject(ctx context.Context, arg sqlc.ListSessionsByProjectParams) ([]sqlc.ListSessionsByProjectRow, error)
	ListActivity(ctx context.Context, arg sqlc.ListActivityParams) ([]sqlc.ListActivityRow, error)
	ListRunningActivity(ctx context.Context, arg sqlc.ListRunningActivityParams) ([]sqlc.ListRunningActivityRow, error)
	// IMM-2505.
	ListOpenActivity(ctx context.Context, arg sqlc.ListOpenActivityParams) ([]sqlc.ListOpenActivityRow, error)
	UpsertSessionRead(ctx context.Context, arg sqlc.UpsertSessionReadParams) (int64, error)
	ListRequests(ctx context.Context, arg sqlc.ListRequestsParams) ([]sqlc.ListRequestsRow, error)
	CountActivityByOrganization(ctx context.Context, arg sqlc.CountActivityByOrganizationParams) ([]sqlc.CountActivityByOrganizationRow, error)
	ListLiveActivityScope(ctx context.Context, arg sqlc.ListLiveActivityScopeParams) ([]sqlc.ListLiveActivityScopeRow, error)
	CountActivityByStatus(ctx context.Context, arg sqlc.CountActivityByStatusParams) ([]sqlc.CountActivityByStatusRow, error)
	ListLiveActivityIDs(ctx context.Context, arg sqlc.ListLiveActivityIDsParams) ([]pgtype.UUID, error)
	ListSessionMessages(ctx context.Context, sessionID pgtype.UUID) ([]sqlc.SessionMessage, error)
	// IMM-2867, activity.go: the latest completed turn, for last_turn_failed on the read.
	LastEndedSessionTurn(ctx context.Context, sessionID pgtype.UUID) (sqlc.LastEndedSessionTurnRow, error)
	// IMM-2456.
	ListSessionMessagesSince(ctx context.Context, arg sqlc.ListSessionMessagesSinceParams) ([]sqlc.SessionMessage, error)
	// IMM-2027.
	ListQueuedMessageSenders(ctx context.Context, sessionID pgtype.UUID) ([]string, error)
	// IMM-2025.
	PrioritizeSessionMessage(ctx context.Context, arg sqlc.PrioritizeSessionMessageParams) (int64, error)
	CancelQueuedSessionMessage(ctx context.Context, arg sqlc.CancelQueuedSessionMessageParams) (int64, error)
	ListSessionEventsAfter(ctx context.Context, arg sqlc.ListSessionEventsAfterParams) ([]sqlc.SessionEvent, error)
	ListSessionEventsBefore(ctx context.Context, arg sqlc.ListSessionEventsBeforeParams) ([]sqlc.SessionEvent, error)
	SessionHasEventsBefore(ctx context.Context, arg sqlc.SessionHasEventsBeforeParams) (bool, error)
	ResumeSession(ctx context.Context, id pgtype.UUID) (sqlc.Session, error)
	UnclaimSession(ctx context.Context, arg sqlc.UnclaimSessionParams) (int64, error)
	LastSessionEventSeq(ctx context.Context, sessionID pgtype.UUID) (int64, error)
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	// IMM-2641, sessionrestart.go.
	ProjectSettingsChangedAt(ctx context.Context, arg sqlc.ProjectSettingsChangedAtParams) (pgtype.Timestamptz, error)
	ListProvidersOfProject(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ProjectProvider, error)
	GetProviderIDByName(ctx context.Context, arg sqlc.GetProviderIDByNameParams) (pgtype.UUID, error)
	// IMM-2779: the organization's slug, for session.md's link to files.
	GetOrganization(ctx context.Context, id pgtype.UUID) (sqlc.Organization, error)
	// IMM-2728: the install-wide default, the last tier createChoice reads.
	GetInstallSettings(ctx context.Context) (sqlc.GetInstallSettingsRow, error)
	// IMM-2730: the organization's default, the tier between the two.
	GetOrganizationSettings(ctx context.Context, organizationID pgtype.UUID) (sqlc.GetOrganizationSettingsRow, error)
	ListProviderChoices(ctx context.Context, organizationID pgtype.UUID) ([]sqlc.ListProviderChoicesRow, error)
	// Idempotency keys (IMM-2218, sessionidempotency.go).
	CreateSessionWithIdempotencyKey(ctx context.Context, arg sqlc.CreateSessionWithIdempotencyKeyParams) (sqlc.Session, error)
	GetSessionByIdempotencyKey(ctx context.Context, arg sqlc.GetSessionByIdempotencyKeyParams) (sqlc.Session, error)
	ExpireSessionKey(ctx context.Context, arg sqlc.ExpireSessionKeyParams) (int64, error)
	ClearSessionKey(ctx context.Context, id pgtype.UUID) (int64, error)
	GetSessionMessageByIdempotencyKey(ctx context.Context, arg sqlc.GetSessionMessageByIdempotencyKeyParams) (sqlc.SessionMessage, error)
	ExpireMessageKey(ctx context.Context, arg sqlc.ExpireMessageKeyParams) (int64, error)
	ExpireSessionKeys(ctx context.Context, retentionSeconds float64) (int64, error)
	ExpireMessageKeys(ctx context.Context, retentionSeconds float64) (int64, error)
	// IMM-2220.
	InsertSessionAttachment(ctx context.Context, arg sqlc.InsertSessionAttachmentParams) error
	DeleteSessionAttachments(ctx context.Context, arg sqlc.DeleteSessionAttachmentsParams) (int64, error)
	SessionAttachmentBytes(ctx context.Context, sessionID pgtype.UUID) (int64, error)
	ListSessionAttachments(ctx context.Context, arg sqlc.ListSessionAttachmentsParams) ([]sqlc.ListSessionAttachmentsRow, error)
	// IMM-2027.
	RedirectSession(ctx context.Context, arg sqlc.RedirectSessionParams) (sqlc.Session, error)
	// IMM-2716.
	ChangeSessionModel(ctx context.Context, arg sqlc.ChangeSessionModelParams) (sqlc.ChangeSessionModelRow, error)
	ChangeSessionImage(ctx context.Context, arg sqlc.ChangeSessionImageParams) (sqlc.ChangeSessionImageRow, error)
	// IMM-2417.
	AddProjectPermissionRule(ctx context.Context, arg sqlc.AddProjectPermissionRuleParams) (sqlc.ProjectPermissionRule, error)
	DeleteProjectPermissionRule(ctx context.Context, arg sqlc.DeleteProjectPermissionRuleParams) (int64, error)
	// IMM-2906: the effective list, tiers and switch-offs included.
	ListProjectPermissionRuleView(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListProjectPermissionRuleViewRow, error)
	// IMM-2449.
	DeleteSession(ctx context.Context, arg sqlc.DeleteSessionParams) (int64, error)
	// IMM-2652: sub-sessions a delete removes with its session.
	CountSessionDescendants(ctx context.Context, id pgtype.UUID) (int64, error)
	ListSessionDescendantIDs(ctx context.Context, id pgtype.UUID) ([]pgtype.UUID, error)
	ListRunningSessionDescendantTitles(ctx context.Context, id pgtype.UUID) ([]string, error)
	ListProjectSessionIDsByStatus(ctx context.Context, arg sqlc.ListProjectSessionIDsByStatusParams) ([]pgtype.UUID, error)
	CountProjectSessionsByStatus(ctx context.Context, arg sqlc.CountProjectSessionsByStatusParams) (int64, error)
	// IMM-2466.
	StopDormantSession(ctx context.Context, arg sqlc.StopDormantSessionParams) (sqlc.StopDormantSessionRow, error)
	ReopenStoppedSession(ctx context.Context, arg sqlc.ReopenStoppedSessionParams) (sqlc.Session, error)
	// DismissSession and ListDismissedSessionIDs: IMM-2618.
	DismissSession(ctx context.Context, id pgtype.UUID) (pgtype.UUID, error)
	ListDismissedSessionIDs(ctx context.Context, ids []pgtype.UUID) ([]pgtype.UUID, error)
	// IMM-2747.
	// IMM-2749, personalmcpswitches.go.
	GetProjectPersonalMCPSwitches(ctx context.Context, projectID pgtype.UUID) (sqlc.GetProjectPersonalMCPSwitchesRow, error)
	// IMM-2455.
	LatestSessionContextUsage(ctx context.Context, sessionID pgtype.UUID) (sqlc.LatestSessionContextUsageRow, error)
	// IMM-2958: the owner's opt-in for participants on a subscription session.
	GetSessionSubscriptionShare(ctx context.Context, sessionID pgtype.UUID) (sqlc.SessionSubscriptionShare, error)
	// IMM-3057, sessiongoal.go.
	GetSessionGoal(ctx context.Context, sessionID pgtype.UUID) (sqlc.SessionGoal, error)
	SetSessionGoal(ctx context.Context, arg sqlc.SetSessionGoalParams) (sqlc.SessionGoal, error)
	ClearSessionGoal(ctx context.Context, arg sqlc.ClearSessionGoalParams) (sqlc.SessionGoal, error)
	RecordSessionGoalOutcome(ctx context.Context, arg sqlc.RecordSessionGoalOutcomeParams) (sqlc.SessionGoal, error)
	// IMM-3060, sessiongoalproposal.go.
	GetSessionGoalProposal(ctx context.Context, sessionID pgtype.UUID) (sqlc.SessionGoalProposal, error)
	SetSessionGoalProposal(ctx context.Context, arg sqlc.SetSessionGoalProposalParams) (sqlc.SessionGoalProposal, error)
	DeleteSessionGoalProposal(ctx context.Context, arg sqlc.DeleteSessionGoalProposalParams) (sqlc.SessionGoalProposal, error)
	ApproveSessionGoalProposal(ctx context.Context, arg sqlc.ApproveSessionGoalProposalParams) (sqlc.SessionGoal, error)
	SetSessionSubscriptionShare(ctx context.Context, arg sqlc.SetSessionSubscriptionShareParams) error
	DeleteSessionSubscriptionShare(ctx context.Context, sessionID pgtype.UUID) error
	// IMM-2959: the caller's own subscriptions and personal default setting.
	ListClaudeSubscriptions(ctx context.Context, ownerUserID string) ([]sqlc.UserClaudeSubscription, error)
	GetUserSettings(ctx context.Context, userID string) (sqlc.UserSetting, error)
}

// SessionAPI serves project sessions.
type SessionAPI struct {
	q      sessionQueries
	runner *sessionRunner
	log    *zap.Logger
	// resumeWait, when set, runs just before a message waits for another
	// request's resume (a test seam, so a test can tell the wait began).
	resumeWait func()
	// goalKickBeforeSend, when set, runs in a goal kick just before it re-reads
	// the goal and sends (a test seam, so a test can change the goal there).
	goalKickBeforeSend func()
	// plan checks a harness, provider and model and builds the harness env,
	// as the planner does (HarnessPlanner.plan); a field so a test can supply
	// one without Postgres.
	plan func(ctx context.Context, org pgtype.UUID, c LabConfig) (labPlan, error)
	// subscriptions opens a user's Claude subscription for a launch on it
	// (ClaudeSubscriptionAPI, IMM-2958), and planSubscription builds the plan
	// of such a launch (HarnessPlanner.planSubscription); nil refuses a launch
	// on a subscription (503).
	subscriptions    SubscriptionLauncher
	planSubscription func(harness, subscription, owner, model string) (labPlan, error)
	// withEgress fills a launch's plan with the provider's own addresses
	// and a local model's context window (HarnessPlanner.forLaunch); nil
	// leaves the plan as it is. Only the paths that
	// launch call it.
	withEgress func(ctx context.Context, p labPlan) (labPlan, error)
	// mcpServers names the project's enabled MCP servers for a launch's
	// config (MCPStore.EnabledNames, IMM-2675); nil launches with none.
	mcpServers func(ctx context.Context, project pgtype.UUID) ([]string, error)
	// mcpTools reads the project's tool selections per server for a launch's
	// config (MCPStore.ToolSelections, IMM-2870); nil restricts nothing.
	mcpTools func(ctx context.Context, project pgtype.UUID) (map[string][]string, error)
	// skills resolves a launch's skills (SessionAPI.WithSkills, IMM-2878); nil
	// launches with none.
	skills SkillSource
	// personalMCP lists a user's enabled personal MCP servers and the name
	// the notices call them (MCPStore.PersonalLaunch, IMM-2747); nil attaches
	// none.
	personalMCP func(ctx context.Context, owner string) (names []string, ownerName string, err error)
	// projectSecrets opens a project's secrets for a launch
	// (ProjectSecretAPI.LaunchEnv, IMM-2461); nil launches with none.
	projectSecrets func(ctx context.Context, project pgtype.UUID) (map[string]string, error)
	// instructions composes the agent instructions of a launch, the
	// organization's and the project's
	// (ProjectInstructionAPI.LaunchInstructions, IMM-2566); nil launches with
	// the fixed line alone.
	instructions func(ctx context.Context, project, org pgtype.UUID) (string, error)
	// projectEgress resolves a project's egress allow-list for a launch
	// (ProjectEgressAPI.LaunchServiceEgress, IMM-2464); nil launches with
	// none.
	projectEgress func(ctx context.Context, project pgtype.UUID) (EgressLaunch, error)
	// internetEgress reads a project's internet egress toggle for a launch
	// (ProjectEgressAPI.LaunchInternetEgress, IMM-2486); nil launches
	// without it.
	internetEgress func(ctx context.Context, project pgtype.UUID) (bool, error)
	// mounters is the registry whose kinds add volumes to a session's pod
	// (integrations.SessionMounter, IMM-3030); nil mounts none. mountHost
	// builds the Host a mounter is handed for an organization; nil hands it
	// a nil Host, which a mounter that reads only its own stored config
	// (volumes) never touches.
	mounters  *integrations.Registry
	mountHost func(orgID string) integrations.Host
	// githubAccess mints a launch's scoped GitHub token (IMM-3004); nil
	// launches without one.
	githubAccess *GitHubSessionAccess
	// sessionIntegrations lists a launch's integrations for session.md
	// (IMM-3054); nil lists none.
	sessionIntegrations *SessionIntegrations
	// repoWorkspaces removes a deleted session's repository workspace claims
	// (IMM-3041, WithRepoWorkspaces); nil removes none.
	repoWorkspaces volumes.SessionRepoRemover
	// reposRetention, repoLister and reposQ are the repository workspace sweep
	// (IMM-3136, WithReposRetention): how long an unmounted claim is kept, what
	// lists the claims, and the released mark's store. A retention of 0 keeps
	// every claim.
	reposRetention time.Duration
	repoLister     volumes.SessionRepoLister
	reposQ         reposReleasedQueries
	// childRetention is how long an ended sub-agent session is kept before
	// the child sweep deletes it (IMM-3115, WithChildRetention); 0 keeps them.
	childRetention time.Duration
	// kubeNamespace is the agents namespace the project ServiceAccounts live
	// in (IMM-2763), empty when the runtime is not Kubernetes; a launch's
	// session.md names the account's subject from it.
	kubeNamespace string
	// kubeBindings reads the roles the project's ServiceAccount holds at
	// launch (KubeBindingReader.Bindings, IMM-2963); nil leaves session.md
	// saying the roles could not be read. kubeAPIServer is whether the install
	// configured the API server egress rule.
	kubeBindings  func(ctx context.Context, namespace, serviceAccount string) ([]agentdocs.KubeBinding, error)
	kubeAPIServer bool
	// launchImage is the harness image a new session of a project runs
	// (HarnessImageAPI.LaunchImage, IMM-2483); nil runs the stock image and
	// refuses a create that names one.
	launchImage func(ctx context.Context, project pgtype.UUID, imageID string) (LaunchedImage, error)
	// harnessCLI chooses the harness CLI image a launch injects and reads the
	// one a session recorded (IMM-3087); nil injects none.
	harnessCLI *HarnessInjector
	// imageInCatalog reports whether a catalog image still exists
	// (HarnessImageAPI.InCatalog), read before every resume of a
	// session on a catalog image; nil checks nothing.
	imageInCatalog func(ctx context.Context, imageID string) (bool, error)
	// imageResources reads a catalog image's pod resources for a launch
	// (HarnessImageAPI.ImageResources, IMM-2619); nil launches with the
	// driver's defaults.
	imageResources func(ctx context.Context, imageID string) (runtime.Resources, error)
	// resourceCeiling reads the install's ceiling on a profile's and a step's
	// pod resources (ResourceCeilingAPI.Ceiling, IMM-3094); nil is no ceiling.
	resourceCeiling func(ctx context.Context) (runtime.Resources, error)
	// stockImage is the stock image's current reference (the deploy's
	// HUDDLE_LAB_CLAUDE_IMAGE), what a stock session reports as its
	// image_reference, since it is what its next launch runs.
	stockImage string
	// listModels is a provider's upstream model list for the providers
	// list, nil when it cannot be had (ProviderAPI.ListedModels); nil when
	// the server has no provider API, and then no list is filled.
	listModels func(ctx context.Context, id pgtype.UUID) []string
	// caps is the provider API, which knows what each model takes
	// (IMM-2718); nil reads only the providers' overrides.
	caps *ProviderAPI
	// replayPoll and replayWait are how often and how long a repeated
	// request waits for the first send with its idempotency key (IMM-2218);
	// zero takes defaultReplayPoll and defaultReplayWait.
	replayPoll, replayWait time.Duration
	// attachments says where a message's attachments may be fetched from
	// (IMM-2220); nil allows nowhere.
	attachments *AttachmentPolicy
	// activity finds the projects the Activity listing may show a caller
	// (IMM-2251); zero lists nothing.
	activity ActivityAccess
	// attachmentFiles and fileAccess read and authorize attachments by
	// project path (IMM-2432).
	attachmentFiles ProjectFileReader
	fileAccess      ProjectFileAccess
	// The event stream's heartbeat and store-poll intervals and its cap per
	// user (IMM-2407); zero takes the defaults. streamAfterBacklog is a test
	// seam, called once after a stream's first backlog read.
	streamHeartbeat, streamPoll time.Duration
	streamsPerActor             int
	streamAfterBacklog          func()
	// streamReauth is the handler a stream re-authorizes with on each
	// heartbeat (NewStreamReauth); nil refuses to open a stream.
	streamReauth http.Handler
	// The listing stream (IMM-2649): its re-authorization handler
	// (NewListingStreamReauth), the least time between two signals and the
	// stream's lifetime; zero takes the defaults.
	listingReauth                                 http.Handler
	listingGap, listingEventsGap, listingLifetime time.Duration
	// beforeDelete, when set, runs as a delete has stopped the session's
	// run and holds its resume mark, just before the row is deleted
	// (IMM-2449): a test seam.
	beforeDelete func(id string)
	// beforeDormantStop, when set, runs as Stop has checked a session
	// with no run (stored idle or interrupted, no live harness) and holds
	// its resume mark, just before the fenced write (IMM-2466): a test seam.
	beforeDormantStop func(id string)
	// afterDeleteList, when set, runs as a bulk delete has listed its
	// sessions, before it reads or deletes any (IMM-2449): a test seam.
	afterDeleteList func()
	// bulkDeleteBudget bounds how long a bulk delete waits for runs to stop;
	// zero is bulkDeleteWait. A test shortens it.
	bulkDeleteBudget time.Duration
}

// NewSessionAPI returns the session handlers. planner supplies the
// provider and model checks and the harness kinds; pool and planner are used
// only when a handler runs, so the OpenAPI command passes nil. No
// session can start until Start.
func NewSessionAPI(pool *pgxpool.Pool, planner *HarnessPlanner, log *zap.Logger) *SessionAPI {
	if log == nil {
		log = zap.NewNop()
	}
	q := sqlc.New(pool)
	a := &SessionAPI{q: q, runner: newSessionRunner(q, log), log: log}
	a.reposQ = q
	a.runner.repoQuotaText = a.quotaFullText
	// One set of provider slots for the planner and sessions (IMM-2017),
	// so a provider's limit counts both.
	if planner != nil && planner.slots != nil {
		a.runner.slots = planner.slots
	}
	if planner != nil && planner.providers != nil {
		a.listModels = planner.providers.ListedModels
		a.runner.caps = planner.providers
		a.caps = planner.providers
	}
	a.plan = func(ctx context.Context, org pgtype.UUID, c LabConfig) (labPlan, error) {
		if planner == nil {
			return labPlan{}, huma.Error503ServiceUnavailable("conversations cannot launch harnesses on this server")
		}
		return planner.plan(ctx, org, c)
	}
	a.planSubscription = func(harness, subscription, owner, model string) (labPlan, error) {
		if planner == nil {
			return labPlan{}, errSubscriptionsOff()
		}
		return planner.planSubscription(LabConfig{Harness: harness, Model: model}, subscription, owner)
	}
	if planner != nil {
		a.withEgress = planner.forLaunch
	}
	a.runner.autoResume = a.resumeQueued
	a.wireGoal()
	a.runner.afterLaunch = func(ctx context.Context, r *sessionRun) {
		a.catchUpNetwork(ctx, r)
		a.catchUpGoal(ctx, r)
	}
	a.runner.listing.orgOf = func(project string) (string, bool) {
		id, err := parseUUID(project)
		if err != nil {
			return "", false
		}
		ctx, cancel := context.WithTimeout(context.Background(), labWriteTimeout)
		defer cancel()
		p, err := q.GetProject(ctx, id)
		if err != nil {
			return "", false
		}
		return uuidString(p.OrganizationID), true
	}
	a.runner.names = q.GetUsersBySubject
	return a
}

// resumeQueued resumes session id, not in flight here, to send the
// messages it holds queued (IMM-2209): one left when the harness stopped
// between turns, or by a server that stopped. A session in flight, or
// being resumed, is left to that run, which sends them. A refusal that will
// not change (the provider was deleted, the model is no longer allowed, the
// project is gone) gives the queued messages up: they are unqueued as never
// sent, with the reason on the session's summary, so a client waiting
// on one gets its end. Any other refusal (the server cannot launch yet, a
// harness of the session still runs, as during a rolling deploy, a
// store error, its resume mark held with no run here) is resumeRetry: the
// runner tries again after a backoff.
func (a *SessionAPI) resumeQueued(id string) resumeOutcome {
	ctx, cancel := context.WithTimeout(context.Background(), labWriteTimeout)
	defer cancel()
	log := a.log.With(zap.String("session_id", id))
	var uid pgtype.UUID
	if err := uid.Scan(id); err != nil {
		return resumeSettled
	}
	row, err := a.q.GetSession(ctx, uid)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return resumeSettled
	case err != nil:
		log.Warn("session: read it to send its queued messages failed; retrying", zap.Error(err))
		return resumeRetry
	}
	if !sessionResumable(row.Status) {
		return resumeSettled
	}
	if row.SingleReply && row.Status != SessionInterrupted {
		// Never resumed (IMM-2222): a single-reply session answers its
		// first message only, so what it left queued is never sent. Except
		// one a restart interrupted while it waited in its provider's line
		// (IMM-2438): it had no pod and sent nothing, so its first message
		// is still to be answered and the launch is its first. Nothing else
		// leaves a single-reply session interrupted.
		a.giveUpQueued(ctx, row, huma.Error409Conflict(errSingleReply.Error()))
		return resumeSettled
	}
	_, _, err = a.resume(ctx, row, "", "", nil, nil, false, keyedSend{})
	switch {
	case err == nil:
		log.Info("session resumed to send its queued messages")
		return resumeSettled
	case errors.Is(err, errNothingQueued):
		return resumeSettled
	case errors.Is(err, errResumeBusy):
		if a.runner.activeSession(id) != nil {
			// A run is here and sends them.
			return resumeSettled
		}
		// The mark is held with no run here: a Stop or Delete checking the
		// session, which may refuse and leave it as it was, or a resume
		// that may yet fail, or a claim that lost a race. Read it again after
		// a backoff (IMM-2466): one that got resumed or stopped meanwhile
		// then settles.
		log.Info("session: busy with no run here; retrying the resume of its queued messages")
		return resumeRetry
	case resumeRefusalLasts(err):
		a.giveUpQueued(ctx, row, err)
		return resumeSettled
	default:
		log.Info("session: resume to send its queued messages refused for now; retrying", zap.Error(err))
		return resumeRetry
	}
}

// resumeRefusalLasts reports whether err, a resume's refusal, will not
// change by waiting: a 4xx other than a harness of the session still
// running or the session in flight elsewhere (both end on their own)
// and other than 429. A 5xx, and any error without a status, is for now.
func resumeRefusalLasts(err error) bool {
	var se huma.StatusError
	if !errors.As(err, &se) {
		return false
	}
	status := se.GetStatus()
	if status < 400 || status >= 500 || status == http.StatusTooManyRequests {
		return false
	}
	var em *huma.ErrorModel
	if status == http.StatusConflict && errors.As(err, &em) &&
		(em.Detail == errHarnessStillRunning.Error() || em.Detail == errRunningElsewhere.Error() ||
			em.Detail == errProjectDeleting.Error()) {
		// A delete under way may yet fail (IMM-2446): the messages stay
		// queued and the resume is retried. If it finishes, the
		// session's row is gone and the retry settles.
		return false
	}
	return true
}

// giveUpQueued unqueues row's queued messages as never sent, with why on
// its summary (IMM-2209), after a resume refusal that will not change.
// Both writes are fenced at row's generation, so a resume that claimed the
// session since is left alone.
func (a *SessionAPI) giveUpQueued(ctx context.Context, row sqlc.Session, why error) {
	defer a.listingChanged(row.ProjectID)
	log := a.log.With(zap.String("session_id", uuidString(row.ID)))
	var s LabRunSummary
	if len(row.Summary) > 0 {
		if err := json.Unmarshal(row.Summary, &s); err != nil {
			log.Warn("session: read its summary to give up its queued messages failed", zap.Error(err))
		}
	}
	reason := "queued message(s) were not sent: the conversation cannot be resumed: " + refusalText(why)
	s.ErrorCount++
	if len(s.Errors) < maxLabErrors {
		s.Errors = append(s.Errors, reason)
	}
	summary, err := json.Marshal(s)
	if err != nil {
		log.Warn("session: encode its summary failed", zap.Error(err))
		return
	}
	if _, err := a.q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{
		ID: row.ID, Generation: row.Generation, Status: row.Status, Summary: summary,
	}); err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			log.Warn("session: write why its queued messages were not sent failed", zap.Error(err))
		}
		return
	}
	if _, err := a.q.UnqueueSessionMessages(ctx, sqlc.UnqueueSessionMessagesParams{
		SessionID: row.ID, Generation: row.Generation,
	}); err != nil {
		log.Warn("session: unqueue messages failed", zap.Error(err))
		return
	}
	log.Warn("session: its queued messages were not sent; it cannot be resumed", zap.String("reason", reason))
}

// refusalText is a refusal's detail, without huma's status prefix.
func refusalText(err error) string {
	var em *huma.ErrorModel
	if errors.As(err, &em) && em.Detail != "" {
		return em.Detail
	}
	return err.Error()
}

// WithPermissionTimeout sets how long a permission prompt may go unanswered
// before it is denied (IMM-2012), and a question before it times out
// (IMM-2177); settings.DefaultPermissionTimeout until it is called. A d that
// is not positive leaves it unchanged. Call it before Start.
func (a *SessionAPI) WithPermissionTimeout(d time.Duration) *SessionAPI {
	if d > 0 {
		a.runner.heldTimeout = d
	}
	return a
}

// WithStartDeadline sets the runtime's start deadline (config's
// KubeStartDeadline), from which the resume Hello wait is derived
// (helloTimeoutFor): a slow-starting resumed pod is not stopped while
// the driver still lets it start. A d that is not positive leaves the
// default. Call it before Start.
func (a *SessionAPI) WithStartDeadline(d time.Duration) *SessionAPI {
	if d > 0 {
		a.runner.helloTimeout = helloTimeoutFor(d)
	}
	return a
}

// WithAttachmentPolicy sets where a message's attachments may be fetched
// from (IMM-2220); without one every attachment is refused.
func (a *SessionAPI) WithAttachmentPolicy(p *AttachmentPolicy) *SessionAPI {
	a.attachments = p
	return a
}

// Start lets sessions start, launched through launcher and tied to
// ctx. It first marks every session a previous server left running as
// interrupted. Call it once, before serving; call Wait after ctx ends.
func (a *SessionAPI) Start(ctx context.Context, launcher LabLauncher) error {
	// A dispatch request of a harness starts its child here (IMM-2653); set
	// before the runner can launch anything, so no run reads it unsynchronised.
	a.runner.launchChild = a.dispatchChild
	a.runner.deliverSubagent = a.deliverSubagentResult
	a.runner.subagentUndelivered = a.markResultUndelivered
	if err := a.runner.Start(ctx, launcher); err != nil {
		return err
	}
	// Expired idempotency keys (IMM-2218): deleted now and hourly.
	go a.sweepIdempotencyKeys(ctx)
	// Repository workspaces nothing mounts, past their retention (IMM-3136):
	// released now and every few minutes; never when the retention is 0.
	if a.reposRetention > 0 && a.repoLister != nil {
		go a.sweepRepoWorkspaces(ctx)
	}
	// Ended sub-agent sessions past their retention (IMM-3115): deleted now
	// and every few minutes; never when the retention is 0.
	if a.childRetention > 0 {
		go a.sweepEndedChildren(ctx)
	}
	return nil
}

// Sweep marks the sessions a previous server left running as
// interrupted (sessionRunner.Sweep). serve calls it before the hub's
// Cleanup.
func (a *SessionAPI) Sweep(ctx context.Context) error { return a.runner.Sweep(ctx) }

// WakeListings wakes every listing stream for a change of structure (IMM-2831): wired as the listing wake of the
// project, organization and admin user APIs, whose writes change what lists show.
func (a *SessionAPI) WakeListings() {
	if a == nil || a.runner == nil {
		return
	}
	a.runner.listing.notifyAll()
}

// Wait blocks until every session has written its final status.
func (a *SessionAPI) Wait() { a.runner.Wait() }

// launchable reports whether the runner can start a session now.
func (c *sessionRunner) launchable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.launcher != nil && c.base != nil && c.base.Err() == nil
}

// Create is POST /api/v1/projects/{projectID}/conversations: a session
// in the project with one harness, provider and model. Its harness launches
// in the background, so the answer comes at once with the session
// running and its first message (with the prompt id its turn will carry);
// the message is sent once the harness says Hello. A create
// without provider_id takes the project's default provider, and its default
// model too when model is left out (createChoice); the default then goes
// through every check a named provider and model do.
func (a *SessionAPI) Create(ctx context.Context, in *CreateConversationInput) (*ConversationCreatedOutput, error) {
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	if !a.runner.launchable() {
		return nil, huma.Error503ServiceUnavailable(errSessionsUnavailable.Error())
	}
	b := in.Body
	if strings.TrimSpace(b.Message) == "" {
		return nil, huma.Error422UnprocessableEntity("message must not be blank")
	}
	if err := checkMessageNUL(b.Message); err != nil {
		return nil, err
	}
	schema, err := checkedOutputSchema(ctx, b.OutputSchema)
	if err != nil {
		return nil, err
	}
	project, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	harness := b.Harness
	if harness == "" {
		harness = LabHarnessClaude
	}
	if b.PermissionMode != "" {
		if !validPermissionMode(b.PermissionMode) {
			return nil, huma.Error422UnprocessableEntity("permission_mode must be ask, accept_edits or auto")
		}
		// The right turning the mode on later takes (IMM-2606, SetSessionPermissionMode),
		// checked before anything is stored.
		// A token acts as the person who minted it, who may hold the right,
		// so a token is refused outright: a leaked one must not start an
		// agent running tools with nobody watching (IMM-2591).
		if _, viaToken := TokenFromContext(ctx); b.PermissionMode != PermissionModeAsk && (viaToken || !a.mayHold(ctx, by, project.ID, rulesCreatePermission)) {
			return nil, huma.Error403Forbidden("starting a session in Auto or Auto-accept edits needs " + rulesCreatePermission.String() + " held by a signed-in person, not a token")
		}
	}
	var goalObjective, goalCriteria string
	if b.Goal != nil {
		var gerr error
		if goalObjective, goalCriteria, gerr = checkedGoal(*b.Goal); gerr != nil {
			return nil, gerr
		}
	}
	// A repeat of a create whose key the creator already holds in the
	// project answers that create (IMM-2218), before any check that could
	// have changed since: a provider deleted or a model no longer allowed
	// does not turn the repeat into a refusal.
	var digest []byte
	if b.IdempotencyKey != "" {
		digest = createDigest(by, harness, in, hashAttachments(b.Attachments)...)
		if out, found, err := a.replayCreate(ctx, project, by, b.IdempotencyKey, digest); found || err != nil {
			return out, err
		}
	}
	// Checked after the lookup, so a repeat replays even once the allowed
	// origins have changed; nothing is fetched for a repeat.
	reqs, err := a.attachments.checkAttachments(b.Attachments)
	if err != nil {
		return nil, err
	}
	choice, err := a.resolveChoice(ctx, project, b.ProviderID, b.Model, b.SubscriptionID, by)
	if err != nil {
		return nil, err
	}
	p, image, imageID, err := a.createPlan(ctx, project, harness, choice, b.Temperature, b.ImageID, mcpLaunch{starter: by, unattended: b.Unattended})
	if err != nil {
		return nil, err
	}
	attachments, err := a.fetchAttachments(ctx, project.ID, reqs)
	if err != nil {
		return nil, err
	}
	if err := checkDelivery(attachments, a.runner.inlineSupport(ctx, p, true), b.Unattended); err != nil {
		return nil, err
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint session id", err)
	}
	// A session without a title is titled with its project's name
	// (IMM-2712); a given one is kept as sent, trimmed.
	title := strings.TrimSpace(b.Title)
	if title == "" {
		title = defaultSessionTitle(project.Name)
	}
	params := sqlc.CreateSessionParams{
		ID: id, ProjectID: project.ID, CreatedBy: by, Title: title,
		HarnessKind: p.cfg.Harness, ProviderID: p.provider.ID, ProviderName: p.provider.Name,
		Model: p.cfg.Model, Status: SessionRunning, SingleReply: b.SingleReply, Unattended: b.Unattended,
		ImageID: imageID, ImageReference: image.Reference, SubscriptionID: subscriptionUUID(p),
	}
	var row sqlc.Session
	if digest == nil {
		row, err = a.q.CreateSession(ctx, params)
	} else {
		row, err = a.createKeyed(ctx, params, b.IdempotencyKey, digest)
		if errors.Is(err, pgx.ErrNoRows) {
			// Another create took the key first: answer it.
			out, found, err := a.replayCreate(ctx, project, by, b.IdempotencyKey, digest)
			if !found && err == nil {
				err = huma.Error409Conflict(errIdempotencyInProgress.Error())
			}
			return out, err
		}
	}
	if err != nil {
		return nil, a.internal(ctx, "create session", err)
	}
	defer a.listingChanged(project.ID, by)
	// The session starts in the effective default permission mode
	// (IMM-2581, IMM-2928: project, organization, install, else ask), before its harness launches so its first prompt already
	// sees it. A failure leaves it in Ask mode, the safe side. A
	// session a project token creates never inherits the default
	// (IMM-2591): a leaked token must not be able to start an agent running
	// tools with nobody watching, so it starts in Ask and a person turns
	// Auto on.
	_, viaToken := TokenFromContext(ctx)
	switch {
	case b.PermissionMode != "":
		// A mode named in the request wins over every default (IMM-2928).
		a.startPermissionMode(ctx, row.ID, project.ID, by, by, b.PermissionMode)
	case !viaToken:
		a.inheritDefaultPermissionMode(ctx, row.ID, project.ID, by)
	}
	// A create refused after its row was written sent nothing, so a retry
	// with its key (IMM-2218) is a new create rather than a lost one.
	clearKey := func() {
		if digest == nil {
			return
		}
		if _, cerr := a.q.ClearSessionKey(context.WithoutCancel(ctx), row.ID); cerr != nil {
			a.log.Warn("session: clear the key of an unstarted session failed", zap.Error(cerr))
		}
	}
	if err := a.storeAttachments(ctx, row.ID, attachments); err != nil {
		if _, serr := a.q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: row.ID, Status: SessionFailed, Generation: row.Generation}); serr != nil {
			a.log.Warn("session: mark unstarted session failed", zap.Error(serr))
		}
		clearKey()
		return nil, err
	}
	// The goal given at create (IMM-3057), stored before the harness launches.
	if b.Goal != nil {
		if _, gerr := a.q.SetSessionGoal(ctx, sqlc.SetSessionGoalParams{SessionID: row.ID, Objective: goalObjective, Criteria: goalCriteria, UpdatedBy: by}); gerr != nil {
			if _, serr := a.q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: row.ID, Status: SessionFailed, Generation: row.Generation}); serr != nil {
				a.log.Warn("session: mark unstarted session failed", zap.Error(serr))
			}
			clearKey()
			return nil, a.internal(ctx, "set session goal", gerr)
		}
	}
	// The first message is recorded before launchSession returns and
	// before the harness can say Hello, so it is answered here as stored.
	r, first, err := a.runner.launchSession(row, p, b.Message, schema, b.Temperature, false, nil, attachments...)
	if err != nil {
		// The server began shutting down between the check above and here.
		if _, serr := a.q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: row.ID, Generation: row.Generation, Status: SessionFailed}); serr != nil {
			a.log.Warn("session: mark unstarted session failed", zap.Error(serr))
		}
		clearKey()
		if errors.Is(err, errProjectDeleting) {
			return nil, huma.Error409Conflict(errProjectDeleting.Error())
		}
		return nil, huma.Error503ServiceUnavailable(errSessionsUnavailable.Error())
	}
	if b.Goal != nil {
		// The goal given at create is a person's setting of it too (IMM-3071), recorded as a PUT records it.
		a.personGoalNotice(ctx, row, by, GoalActionSet, "set the goal: "+goalObjective, goalCriteria)
	}
	out := &ConversationCreatedOutput{}
	out.Body.Conversation = a.fromRow(row, r)
	out.Body.Message = sessionMessageFromPrompt(first)
	a.log.Info("session started",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project_id", uuidString(project.ID)),
		zap.String("session_id", out.Body.Conversation.ID))
	return out, nil
}

// createPlan is the launch plan of a new session in project, with the
// harness image it runs (IMM-2483) and that image's id for the row: every
// check and every resolution a create makes before its row is written, so a
// refusal leaves no session. Create and the server's dispatch of a
// child session (IMM-2653) share it, which is what keeps a child from
// being given anything a create would have refused: the provider and model
// must still be allowed, the image must be one the project allows, and the
// project's secrets, instructions, egress and the image's resources are
// resolved the same way.
func (a *SessionAPI) createPlan(ctx context.Context, project sqlc.Project, harness string, choice sessionChoice, temp *float64, imageRaw string, l mcpLaunch) (labPlan, LaunchedImage, pgtype.UUID, error) {
	p, err := a.checkChoice(ctx, project, harness, choice)
	if err != nil {
		return labPlan{}, LaunchedImage{}, pgtype.UUID{}, choice.explain(err)
	}
	if err := checkTemperature(p, temp); err != nil {
		return labPlan{}, LaunchedImage{}, pgtype.UUID{}, err
	}
	// The harness image (IMM-2483), checked before anything is opened or
	// fetched.
	image, err := a.createImage(ctx, project.ID, imageRaw)
	if err != nil {
		return labPlan{}, LaunchedImage{}, pgtype.UUID{}, err
	}
	var imageID pgtype.UUID
	if image.ID != "" {
		if err := imageID.Scan(image.ID); err != nil {
			return labPlan{}, LaunchedImage{}, pgtype.UUID{}, a.internal(ctx, "parse the image id", err)
		}
	}
	// A create launches, so it opens the project's secrets (IMM-2461),
	// before the row is written: a refusal leaves no session.
	if p, err = a.withProjectSecrets(ctx, project.ID, p); err != nil {
		return labPlan{}, LaunchedImage{}, pgtype.UUID{}, err
	}
	// And its agent instructions (IMM-2566).
	if p, err = a.withInstructions(ctx, project.ID, project.OrganizationID, p); err != nil {
		return labPlan{}, LaunchedImage{}, pgtype.UUID{}, err
	}
	// And resolves the project's egress allow-list (IMM-2464).
	if p, err = a.withProjectEgress(ctx, project.ID, p); err != nil {
		return labPlan{}, LaunchedImage{}, pgtype.UUID{}, err
	}
	// And the project's volume mounts (IMM-3030).
	if p, err = a.withMounts(ctx, project, p); err != nil {
		return labPlan{}, LaunchedImage{}, pgtype.UUID{}, err
	}
	// And a token for its linked GitHub repositories (IMM-3004).
	p = a.withGitHubAccess(ctx, project, p)
	p = a.withIntegrations(ctx, project, p)
	// And its image's pod resources (IMM-2619).
	if p, err = a.withImageResources(ctx, image.ID, p); err != nil {
		return labPlan{}, LaunchedImage{}, pgtype.UUID{}, err
	}
	// And the MCP servers its agent may use (IMM-2675). A dispatched child
	// is built here too, so it gets the same rule as a root.
	p = a.withMCPServers(ctx, project.ID, l, p)
	// And the skills it may use (IMM-2878); a dispatched child's are replaced
	// by its parent's (dispatchChild).
	p = a.withSkills(ctx, project.ID, l.unattended, p)
	p.projectName = project.Name
	p.projectSlug = project.Slug
	if p.orgSlug, err = a.organizationSlug(ctx, project.OrganizationID); err != nil {
		return labPlan{}, LaunchedImage{}, pgtype.UUID{}, err
	}
	return p, image, imageID, nil
}

// organizationSlug is the slug of org, for session.md's link to files (IMM-2779).
// An organization with no row has no slug, so the link omits its org.
func (a *SessionAPI) organizationSlug(ctx context.Context, org pgtype.UUID) (string, error) {
	row, err := a.q.GetOrganization(ctx, org)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	case err != nil:
		return "", a.internal(ctx, "read the organization's slug", err)
	}
	return row.Slug, nil
}

// sessionChoice is the provider and model a create uses, and how much
// of it came from a default.
type sessionChoice struct {
	provider, model string
	// defaultProvider: provider_id was left out, so provider is the
	// default of tier. defaultModel: model was left out too.
	defaultProvider, defaultModel bool
	// tier is the default's tier, "project", "organization" or "install";
	// empty when provider_id was sent.
	tier string
	// profile and profileTier name the dispatch profile the provider and model
	// came from (IMM-2892), so a refusal says which profile was refused.
	// Empty when the choice is the request's own or the parent's.
	profile, profileTier string
	// subscription is the Claude subscription the choice runs on (IMM-2958),
	// owned by owner; provider is then empty.
	subscription, owner string
}

// Tiers of a default provider, in the order createChoice tries them.
const (
	tierProject      = "project"
	tierOrganization = "organization"
	tierInstall      = "install"
)

// tierDefault is one tier's default provider and model as stored: model
// unset means the tier has none (skipped); model set with no provider means
// its provider was deleted (a refusal at that tier, never a fall through to
// a provider with a different bill).
type tierDefault struct {
	tier     string
	provider pgtype.UUID
	model    pgtype.Text
}

// resolveChoice is createChoice with the organization and install defaults
// read when they are needed: provider_id left out and nothing nearer
// deciding. The organization's is read when the project has no default of
// its own, the install's only when the organization has none either. A
// default that cannot be read is a 500, never a fall through.
func (a *SessionAPI) resolveChoice(ctx context.Context, project sqlc.Project, providerID, model, subscriptionID, owner string) (sessionChoice, error) {
	if subscriptionID = strings.TrimSpace(subscriptionID); subscriptionID != "" {
		return subscriptionChoice(providerID, model, subscriptionID, owner)
	}
	if strings.TrimSpace(providerID) == "" && strings.TrimSpace(model) == "" {
		// IMM-2959: with nothing named, the caller's own default subscription
		// decides first when they asked for that, exactly as GET .../providers
		// shows (default_source subscription).
		if _, def, err := a.subscriptionChoices(ctx, project, owner); err != nil {
			return sessionChoice{}, err
		} else if def != nil {
			return subscriptionChoice("", def.Model, def.SubscriptionID, owner)
		}
	}
	var org, install tierDefault
	if strings.TrimSpace(providerID) == "" {
		var err error
		if org, install, err = a.tierDefaults(ctx, project); err != nil {
			return sessionChoice{}, err
		}
	}
	return createChoice(project, org, install, providerID, model)
}

// tierDefaults reads the organization and install defaults as a create
// needs them: the organization's when the project has no default of its
// own, the install's only when the organization has none either. Both come
// back tagged with their tier. A default that cannot be read is a 500, never
// a fall through. GET .../providers reads them here too, so what it shows
// is what a create does.
func (a *SessionAPI) tierDefaults(ctx context.Context, project sqlc.Project) (org, install tierDefault, err error) {
	org.tier, install.tier = tierOrganization, tierInstall
	if project.DefaultModel.Valid {
		return org, install, nil
	}
	row, err := a.q.GetOrganizationSettings(ctx, project.OrganizationID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return org, install, a.internal(ctx, "read the organization default", err)
	default:
		org.provider, org.model = row.DefaultProviderID, row.DefaultModel
	}
	if !org.model.Valid {
		irow, err := a.q.GetInstallSettings(ctx)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return org, install, a.internal(ctx, "read the install default", err)
		default:
			install.provider, install.model = irow.DefaultProviderID, irow.DefaultModel
		}
	}
	return org, install, nil
}

// decidingTier is the first tier with a model, in the order a create tries
// them: the project's, the organization's, the install's. Its provider may
// be unset (deleted), which createChoice refuses and GET .../providers shows
// as no usable default. ok is false when no tier has a default.
func decidingTier(project sqlc.Project, org, install tierDefault) (tierDefault, bool) {
	for _, t := range []tierDefault{{tier: tierProject, provider: project.DefaultProviderID, model: project.DefaultModel}, org, install} {
		if t.model.Valid {
			return t, true
		}
	}
	return tierDefault{}, false
}

// createChoice is the provider and model a create's provider_id and model
// (trimmed) give in project. Both sent: those. Neither: the first tier with
// a default, the project's, then the organization's (IMM-2730), then the
// install's (IMM-2728). Only model: that tier's provider with that model.
// Only provider_id: 422, since a model on one provider says nothing about
// another. A default is needed for the last two, and a tier whose provider
// has been deleted is refused as such: its model is set and its provider is
// not, and no later tier is tried.
func createChoice(project sqlc.Project, org, install tierDefault, providerID, model string) (sessionChoice, error) {
	c := sessionChoice{provider: strings.TrimSpace(providerID), model: strings.TrimSpace(model)}
	if c.provider != "" {
		if c.model == "" {
			return c, huma.Error422UnprocessableEntity("model is required when provider_id is given")
		}
		return c, nil
	}
	if t, ok := decidingTier(project, org, install); ok {
		if !t.provider.Valid {
			switch t.tier {
			case tierInstall:
				return c, huma.Error422UnprocessableEntity("the install's default provider has been deleted: pass provider_id and model, or ask the Admin to set a new install default")
			case tierOrganization:
				return c, huma.Error422UnprocessableEntity("the organization's default provider has been deleted: pass provider_id and model, or set a new organization default")
			}
			return c, huma.Error422UnprocessableEntity("the project's default provider has been deleted: pass provider_id and model, or set a new project default")
		}
		c.provider, c.defaultProvider, c.tier = uuidString(t.provider), true, t.tier
		if c.model == "" {
			c.model, c.defaultModel = t.model.String, true
		}
		return c, nil
	}
	return c, huma.Error422UnprocessableEntity("the project has no default provider and model: pass provider_id and model, or set a project default")
}

// explain says, when the provider or model is refused (refusedChoice),
// which part of the choice came from a default, since the caller did not
// name it. Any other error, such as a provider with no credential or a
// harness this server has not set up, is returned as it is.
func (c sessionChoice) explain(err error) error {
	if c.profile != "" {
		// Any refusal of a profile's choice names the profile: the caller
		// named it, not the provider or model, and the project may not
		// have been the one to pick it (an organization or install profile).
		return prefixError(fmt.Sprintf("profile %q (%s tier) is not usable in this project: ", c.profile, c.profileTier), err)
	}
	if !isRefusedChoice(err) {
		return err
	}
	owner := "the project's"
	switch c.tier {
	case tierOrganization:
		owner = "the organization's"
	case tierInstall:
		owner = "the install's"
	}
	switch {
	case c.defaultModel:
		return prefixError(owner+" default provider and model are no longer allowed: ", err)
	case c.defaultProvider:
		return prefixError("using "+owner+" default provider: ", err)
	}
	return err
}

// launchPlan is p with the provider's own addresses, for a path that launches.
func (a *SessionAPI) launchPlan(ctx context.Context, p labPlan) (labPlan, error) {
	if a.withEgress == nil {
		return p, nil
	}
	return a.withEgress(ctx, p)
}

// WithProjectSecrets has every session launch open its project's
// secrets with open (ProjectSecretAPI.LaunchEnv, IMM-2461).
func (a *SessionAPI) WithProjectSecrets(open func(ctx context.Context, project pgtype.UUID) (map[string]string, error)) *SessionAPI {
	a.projectSecrets = open
	return a
}

// withProjectSecrets is p with the project's secrets opened, for a path that
// is about to launch: a create and a resume. A secret that cannot be read or
// opened refuses the launch rather than starting a harness without it; the
// error names at most the secret, never a value.
func (a *SessionAPI) withProjectSecrets(ctx context.Context, project pgtype.UUID, p labPlan) (labPlan, error) {
	if a.projectSecrets == nil {
		return p, nil
	}
	env, err := a.projectSecrets(ctx, project)
	var unopenable errSecretUnopenable
	switch {
	case errors.As(err, &unopenable):
		return labPlan{}, huma.Error409Conflict(unopenable.Error())
	case err != nil:
		a.log.Warn("session: read the project's secrets failed", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("project_id", uuidString(project)), zap.Error(err))
		return labPlan{}, huma.Error503ServiceUnavailable("the project's secrets could not be read, so the conversation was not started; try again")
	}
	p.projectEnv = env
	return p, nil
}

// WithInstructions has every session launch compose its agent
// instructions with compose (ProjectInstructionAPI.LaunchInstructions,
// IMM-2566).
func (a *SessionAPI) WithInstructions(compose func(ctx context.Context, project, org pgtype.UUID) (string, error)) *SessionAPI {
	a.instructions = compose
	return a
}

// withInstructions is p with the launch's agent instructions composed, for a
// path that is about to launch: a create and a resume, so a change applies
// from the next launch. Instructions that cannot be read refuse the launch
// rather than start an agent without what the project asked of it. With none
// wired the agent still gets the fixed line about the sender prefix.
func (a *SessionAPI) withInstructions(ctx context.Context, project, org pgtype.UUID, p labPlan) (labPlan, error) {
	if a.instructions == nil {
		p.instructions = composeAgentInstructions("", "")
		return p, nil
	}
	text, err := a.instructions(ctx, project, org)
	var tooLong errInstructionsCombined
	if errors.As(err, &tooLong) {
		return labPlan{}, huma.Error409Conflict(tooLong.Error() + ", so the conversation was not started")
	}
	if err != nil {
		a.log.Warn("session: read the project's agent instructions failed", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("project_id", uuidString(project)), zap.Error(err))
		return labPlan{}, huma.Error503ServiceUnavailable("the project's agent instructions could not be read, so the conversation was not started; try again")
	}
	p.instructions = text
	return p, nil
}

// WithProjectEgress has every session launch resolve its project's
// egress allow-list with resolve (ProjectEgressAPI.LaunchServiceEgress,
// IMM-2464).
func (a *SessionAPI) WithProjectEgress(resolve func(ctx context.Context, project pgtype.UUID) ([]runtime.ServiceEndpoint, []SessionNotice, error)) *SessionAPI {
	a.projectEgress = func(ctx context.Context, project pgtype.UUID) (EgressLaunch, error) {
		rules, notices, err := resolve(ctx, project)
		return EgressLaunch{Rules: rules, Notices: notices}, err
	}
	return a
}

// WithEgressLaunch is WithProjectEgress for a resolver that also returns the
// Services the rules reach (ProjectEgressAPI.LaunchEgress, IMM-2911), which
// session.md lists.
func (a *SessionAPI) WithEgressLaunch(resolve func(ctx context.Context, project pgtype.UUID) (EgressLaunch, error)) *SessionAPI {
	a.projectEgress = resolve
	return a
}

// WithImages has every create resolve the harness image it runs with
// launch (HarnessImageAPI.LaunchImage, IMM-2483): the image it chose, or the
// project's default; and every resume of a session on a catalog image
// check with inCatalog (HarnessImageAPI.InCatalog) that the global Admin has
// not deleted it.
// stock is the stock image's current reference, which a stock
// session reports.
func (a *SessionAPI) WithImages(launch func(ctx context.Context, project pgtype.UUID, imageID string) (LaunchedImage, error), inCatalog func(ctx context.Context, imageID string) (bool, error), stock string) *SessionAPI {
	a.launchImage, a.imageInCatalog, a.stockImage = launch, inCatalog, stock
	return a
}

// WithImageResources has every launch, a create and every resume, read its
// image's pod resources with read (HarnessImageAPI.ImageResources, IMM-2619).
func (a *SessionAPI) WithImageResources(read func(ctx context.Context, imageID string) (runtime.Resources, error)) *SessionAPI {
	a.imageResources = read
	return a
}

// WithHarnessInjection has every launch of a session on a catalog image inject
// the harness CLI image h chooses and records (IMM-3087), and the session read
// show the one it recorded.
func (a *SessionAPI) WithHarnessInjection(h *HarnessInjector) *SessionAPI {
	a.harnessCLI = h
	a.runner.harnessCLI = h.ImageFor
	return a
}

// WithResourceCeiling has every launch clamp a profile's and a step's pod
// resources to the larger of its image's and the ceiling read with read
// (ResourceCeilingAPI.Ceiling, IMM-3094).
func (a *SessionAPI) WithResourceCeiling(read func(ctx context.Context) (runtime.Resources, error)) *SessionAPI {
	a.resourceCeiling = read
	return a
}

// launchResources is the pod resources of a launch: image's, overridden by
// the profile's and the step's, held to the install ceiling and made valid
// (resolveLaunchResources). It is authoritative whatever was saved. A change
// it makes is logged for session; a ceiling that cannot be read refuses the
// launch (503), as an unreadable image does.
func (a *SessionAPI) launchResources(ctx context.Context, session pgtype.UUID, image, profile, step runtime.Resources) (runtime.Resources, error) {
	if profile.IsZero() && step.IsZero() {
		return image, nil
	}
	var ceiling runtime.Resources
	if a.resourceCeiling != nil {
		var err error
		if ceiling, err = a.resourceCeiling(ctx); err != nil {
			a.log.Warn("session: read the resource ceiling failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
			return runtime.Resources{}, huma.Error503ServiceUnavailable("the resource ceiling could not be read, so the conversation was not started; try again")
		}
	}
	res, clamped, err := resolveLaunchResources(image, profile, step, ceiling)
	if len(clamped) > 0 {
		a.log.Warn("session: pod resources held to the ceiling", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("session_id", uuidString(session)), zap.Strings("changed", clamped))
	}
	if err != nil {
		return runtime.Resources{}, huma.Error422UnprocessableEntity("the pod resources are invalid, so the conversation was not started: " + err.Error())
	}
	return res, nil
}

// withImageResources is p with the resources of the catalog image imageID
// (empty: the stock image), for a path that is about to launch. A catalog
// that cannot be read refuses the launch (503) rather than starting a pod
// smaller than its image needs.
func (a *SessionAPI) withImageResources(ctx context.Context, imageID string, p labPlan) (labPlan, error) {
	if a.imageResources == nil {
		return p, nil
	}
	res, err := a.imageResources(ctx, imageID)
	if err != nil {
		a.log.Warn("session: read the image's resources failed", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("image_id", imageID), zap.Error(err))
		return labPlan{}, huma.Error503ServiceUnavailable("the harness image's resources could not be read, so the conversation was not started; try again")
	}
	p.resources = res
	return p, nil
}

// fromRow is sessionFromRow with a stock session's
// image_reference the stock image's current one (IMM-2483): each launch
// runs that, not the reference stored at create.
func (a *SessionAPI) fromRow(row sqlc.Session, live *sessionRun) Conversation {
	c := sessionFromRow(row, live)
	if c.ImageID != nil && *c.ImageID == StockImageID && a.stockImage != "" {
		c.ImageReference = a.stockImage
	}
	return c
}

// errImageRevoked is a resume's refusal for a session whose catalog
// image the global Admin has deleted (IMM-2483).
var errImageRevoked = errors.New("this conversation's image was removed from the catalog, so it cannot be resumed; start a new conversation")

// The notice codes of a resume refused for its image (IMM-2483).
const (
	// NoticeImageRevoked: the session's catalog image was deleted.
	NoticeImageRevoked = "image_revoked"
	// NoticeImageUnchecked: the catalog could not be read to check it.
	NoticeImageUnchecked = "image_unchecked"
)

// checkResumeImage refuses the resume of row when its catalog image has
// been deleted from the catalog (409, lasting: its queued messages are
// given up), or when the catalog cannot be read to tell (503, fail
// closed). An image only removed from the project keeps resuming. The
// stock image, and a session with no image, are not checked. A
// refusal leaves a notice on the session, except a 503 of an
// automatic resume (person false), which is retried after a backoff and
// would leave one per attempt.
func (a *SessionAPI) checkResumeImage(ctx context.Context, row sqlc.Session, person bool) error {
	if a.imageInCatalog == nil || !row.ImageID.Valid || uuidString(row.ImageID) == StockImageID {
		return nil
	}
	ok, err := a.imageInCatalog(ctx, uuidString(row.ImageID))
	switch {
	case err != nil:
		a.log.Warn("session: read the image catalog to resume failed", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("session_id", uuidString(row.ID)), zap.Error(err))
		const msg = "the image catalog could not be read to check this conversation's image, so it was not resumed; try again"
		if person {
			a.storedNotice(ctx, row, SessionNotice{Code: NoticeImageUnchecked, Text: msg})
		}
		return huma.Error503ServiceUnavailable(msg)
	case !ok:
		a.storedNotice(ctx, row, SessionNotice{Code: NoticeImageRevoked, Text: errImageRevoked.Error()})
		return huma.Error409Conflict(errImageRevoked.Error())
	}
	return nil
}

// storedNotice stores n as row's next event, fenced at row's generation,
// for a session with no run here. Best effort: a failure is logged.
func (a *SessionAPI) storedNotice(ctx context.Context, row sqlc.Session, n SessionNotice) {
	ctx = context.WithoutCancel(ctx)
	log := a.log.With(zap.String("session_id", uuidString(row.ID)))
	body, err := json.Marshal(map[string]SessionNotice{"notice": n})
	if err != nil {
		return
	}
	last, err := a.q.LastSessionEventSeq(ctx, row.ID)
	if err != nil {
		log.Warn("session: read its last event for a notice failed", zap.Error(err))
		return
	}
	if _, err := a.q.AppendSessionEvents(ctx, sqlc.AppendSessionEventsParams{
		Seqs: []int64{last + 1}, ReceivedAts: []pgtype.Timestamptz{{Time: a.runner.now(), Valid: true}},
		Kinds: []string{noticeEventKind}, Events: []string{string(body)},
		SessionID: row.ID, Generation: row.Generation,
	}); err != nil {
		log.Warn("session: store a notice failed", zap.String("notice", n.Code), zap.Error(err))
		return
	}
	log.Warn("session: "+n.Text, zap.String("notice", n.Code))
}

// createImage is the image a create runs (IMM-2483): imageID when the
// project allows it, the project's default when imageID is empty. An image
// the project does not allow (removed from it, or never allowed) is 422,
// for a new session only: a resume runs the image stored on the
// session and never asks again (sessionImage).
func (a *SessionAPI) createImage(ctx context.Context, project pgtype.UUID, imageID string) (LaunchedImage, error) {
	if a.launchImage == nil {
		if imageID != "" {
			return LaunchedImage{}, huma.Error422UnprocessableEntity("this server has no harness image catalog, so image_id cannot be chosen",
				&huma.ErrorDetail{Location: "body.image_id", Message: "no image catalog", Value: imageID})
		}
		return LaunchedImage{}, nil
	}
	if imageID != "" {
		// Canonical, so an id in capitals names the same image.
		var u pgtype.UUID
		if err := u.Scan(imageID); err == nil && u.Valid {
			imageID = uuidString(u)
		}
	}
	img, err := a.launchImage(ctx, project, imageID)
	switch {
	case errors.Is(err, ErrImageNotAllowed) && imageID != "":
		return LaunchedImage{}, huma.Error422UnprocessableEntity("the project does not allow that harness image: it was removed from the project, or never allowed; GET .../images lists the images a new conversation may run",
			&huma.ErrorDetail{Location: "body.image_id", Message: "not allowed in the project", Value: imageID})
	case errors.Is(err, ErrImageNotAllowed):
		return LaunchedImage{}, huma.Error422UnprocessableEntity("the project has no default harness image: pass image_id, or ask a project manager to set a default")
	case err != nil:
		a.log.Warn("session: read the project's harness images failed", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("project_id", uuidString(project)), zap.Error(err))
		return LaunchedImage{}, huma.Error503ServiceUnavailable("the project's harness images could not be read, so the conversation was not started; try again")
	}
	return img, nil
}

// sessionImage is the image a launch of row runs (IMM-2483): the
// reference its create stored, on every launch and resume, so a catalog
// image removed from the project or edited since keeps running what it
// started with. The stock image, and a session stored before images
// could be chosen (no reference), run stock, the deploy's current harness
// (HUDDLE_LAB_CLAUDE_IMAGE): the stock image is by definition the image
// the deploy sets, and pinning it would resume a session on a harness
// older than the API it talks to (docs/harness-images.md).
func sessionImage(row sqlc.Session, stock string) string {
	if row.ImageReference == "" || uuidString(row.ImageID) == StockImageID {
		return stock
	}
	return row.ImageReference
}

// WithInternetEgress has every session launch read its project's
// internet egress toggle with read (ProjectEgressAPI.LaunchInternetEgress,
// IMM-2486).
func (a *SessionAPI) WithInternetEgress(read func(ctx context.Context, project pgtype.UUID) (bool, error)) *SessionAPI {
	a.internetEgress = read
	return a
}

// WithKubeNamespace has every session launch name its project's ServiceAccount
// subject in session.md (IMM-2763, IMM-2766), in the agents namespace ns.
func (a *SessionAPI) WithKubeNamespace(ns string) *SessionAPI {
	a.kubeNamespace = ns
	return a
}

// WithKubeBindings has every session launch list the roles bound to its
// project's ServiceAccount in session.md (IMM-2963). apiServer is whether the
// install configured the API server egress rule, which session.md reports.
func (a *SessionAPI) WithKubeBindings(read func(ctx context.Context, namespace, serviceAccount string) ([]agentdocs.KubeBinding, error), apiServer bool) *SessionAPI {
	a.kubeBindings, a.kubeAPIServer = read, apiServer
	return a
}

// KubeBindingsWired reports whether WithKubeBindings gave launches a reader.
func (a *SessionAPI) KubeBindingsWired() bool { return a.kubeBindings != nil }

// KubeNamespace is the namespace WithKubeNamespace set, empty when none.
func (a *SessionAPI) KubeNamespace() string { return a.kubeNamespace }

// WithSessionMounters makes every launch and resume mount, into the session's
// pod, what each kind in reg that implements integrations.SessionMounter says
// the project has (IMM-3030).
func (a *SessionAPI) WithSessionMounters(reg *integrations.Registry, host func(orgID string) integrations.Host) *SessionAPI {
	a.mounters, a.mountHost = reg, host
	return a
}

// withMounts is p with the project's volume mounts as they are now, asked of
// every kind that is a SessionMounter in kind order. Create, a dispatched
// child (createPlan) and a resume or restart (resume) all call it, so the
// four launch paths get the same mounts. A mounter that fails refuses the
// launch (503) rather than launching without its volumes: a session that
// expects /mnt/<name> and does not have it would write to the pod's own disk
// and lose the data when the pod goes.
func (a *SessionAPI) withMounts(ctx context.Context, project sqlc.Project, p labPlan) (labPlan, error) {
	if a.mounters == nil {
		return p, nil
	}
	call := integrations.Call{OrganizationID: uuidString(project.OrganizationID), ProjectID: uuidString(project.ID)}
	var h integrations.Host
	if a.mountHost != nil {
		h = a.mountHost(call.OrganizationID)
	}
	var mounts []integrations.Mount
	for _, kind := range a.mounters.Kinds() {
		i, err := a.mounters.Get(kind)
		if err != nil {
			return labPlan{}, a.internal(ctx, "read the integration "+kind, err)
		}
		m, ok := i.(integrations.SessionMounter)
		if !ok {
			continue
		}
		ms, err := m.SessionMounts(ctx, h, call)
		if err != nil {
			a.log.Warn("session: an integration's volume mounts could not be read", zap.String("request_id", RequestIDFromContext(ctx)),
				zap.String("project_id", call.ProjectID), zap.String("kind", kind), zap.Error(err))
			return labPlan{}, huma.Error503ServiceUnavailable("the project's volumes could not be prepared; ask a project manager to check the Volumes settings")
		}
		mounts = append(mounts, ms...)
	}
	p.mounts = mounts
	return p, nil
}

// withProjectEgress is p with the project's allow-list resolved and its
// internet egress toggle read (IMM-2486), for a path
// that is about to launch: a create and a resume. A list that cannot be read
// refuses the launch (503); a discovery outage or an entry that cannot be
// applied does not, and becomes a notice on the session instead
// (LaunchServiceEgress).
func (a *SessionAPI) withProjectEgress(ctx context.Context, project pgtype.UUID, p labPlan) (labPlan, error) {
	// The session's Kubernetes access, for session.md (IMM-2766): the subject
	// its pod runs as, and (IMM-2963) the roles bound to it. A binding list
	// that cannot be read never refuses the launch: the file says so.
	if a.kubeNamespace != "" {
		sa := "proj-" + uuidString(project)
		p.kubeAccess = "system:serviceaccount:" + a.kubeNamespace + ":" + sa
		p.kubeAPIServer = a.kubeAPIServer
		if a.kubeBindings == nil {
			p.kubeBindingsUnknown = true
		} else if bs, err := a.kubeBindings(ctx, a.kubeNamespace, sa); err != nil {
			a.log.Warn("session: read the project's role bindings failed", zap.String("request_id", RequestIDFromContext(ctx)),
				zap.String("project_id", uuidString(project)), zap.Error(err))
			p.kubeBindingsUnknown = true
		} else {
			p.kubeBindings = bs
		}
	}
	if a.internetEgress != nil {
		on, err := a.internetEgress(ctx, project)
		if err != nil {
			a.log.Warn("session: read the project's internet egress failed", zap.String("request_id", RequestIDFromContext(ctx)),
				zap.String("project_id", uuidString(project)), zap.Error(err))
			return labPlan{}, huma.Error503ServiceUnavailable("the project's internet egress setting could not be read, so the conversation was not started; try again")
		}
		p.internetEgress = on
	}
	if a.projectEgress == nil {
		return p, nil
	}
	launch, err := a.projectEgress(ctx, project)
	if err != nil {
		a.log.Warn("session: read the project's egress allow-list failed", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("project_id", uuidString(project)), zap.Error(err))
		return labPlan{}, huma.Error503ServiceUnavailable("the project's egress allow-list could not be read, so the conversation was not started; try again")
	}
	p.serviceEgress, p.egressNotices, p.egressServices = launch.Rules, launch.Notices, launch.Services
	return p, nil
}

// checkChoice runs a create's provider and model checks: the provider
// reference, providerListed, plan and allowed, in that order.
func (a *SessionAPI) checkChoice(ctx context.Context, project sqlc.Project, harness string, c sessionChoice) (labPlan, error) {
	if c.subscription != "" {
		// Opened for its owner on every launch (IMM-2958). The project's
		// provider list and allowed models are about providers, which a
		// subscription is not.
		p, err := a.subscriptionPlan(ctx, harness, c.owner, c.subscription, c.model)
		if err != nil {
			return labPlan{}, err
		}
		// A create launches, so it resolves the CLI's hosts like a provider's.
		if p, err = a.launchPlan(ctx, p); err != nil {
			return labPlan{}, err
		}
		if err := a.allowed(ctx, project, p, true); err != nil {
			return labPlan{}, err
		}
		return p, nil
	}
	provider, err := a.providerRef(ctx, project.OrganizationID, c.provider)
	if err != nil {
		return labPlan{}, err
	}
	if err := a.providerListed(ctx, project, provider); err != nil {
		return labPlan{}, err
	}
	p, err := a.plan(ctx, project.OrganizationID, LabConfig{Harness: harness, ProviderID: provider, Model: c.model})
	if err != nil {
		return labPlan{}, err
	}
	// A create launches, so it resolves the provider's addresses.
	if p, err = a.launchPlan(ctx, p); err != nil {
		return labPlan{}, err
	}
	if err := a.allowed(ctx, project, p, true); err != nil {
		return labPlan{}, err
	}
	return p, nil
}

// providerRef is the provider id a create's provider_id names: the value
// in canonical form when it parses as a uuid (an id, never looked up as a
// name), or
// else the id of the provider with that name (IMM-2179), so a client
// holding only a project token, which cannot list providers, can name one.
// A name no provider has is returned as it is, and plan then refuses it as
// it refuses an unknown id: 422 no such provider, the same answer.
func (a *SessionAPI) providerRef(ctx context.Context, org pgtype.UUID, raw string) (string, error) {
	if u, err := parseUUID(raw); err == nil {
		return uuidString(u), nil
	}
	id, err := providerIDByName(ctx, a.q, org, raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return raw, nil
	}
	if err != nil {
		return "", a.internal(ctx, "read provider", err)
	}
	return uuidString(id), nil
}

// errNoSuchProvider is the one answer for a provider the caller may not
// use here: one that does not exist (HarnessPlanner.plan) and one the project's
// allowed_providers leaves out.
func errNoSuchProvider() error {
	return refusedChoice{huma.Error422UnprocessableEntity("no such provider")}
}

// providerListed answers errNoSuchProvider unless the project may use the
// provider id names at all. It runs before plan, which reads the provider
// and could otherwise answer differently for one that exists (its model
// check), so a caller cannot tell a provider outside its project's
// allowed_providers from one that does not exist, whether it named it by
// name or by id. The model is checked afterwards, by allowed.
func (a *SessionAPI) providerListed(ctx context.Context, project sqlc.Project, id string) error {
	if !project.RestrictProviders {
		return nil
	}
	rows, err := a.q.ListProvidersOfProject(ctx, project.ID)
	if err != nil {
		return a.internal(ctx, "list project providers", err)
	}
	for _, p := range db.ProjectAccessFromRows(project, rows).Providers {
		if p.ProviderID == id {
			return nil
		}
	}
	return errNoSuchProvider()
}

// allowed answers 422 unless the project may use p's provider and model.
// pick says the request chooses the model (a create), which must then also
// be one the provider's upstream lists where nothing else limits it
// (checkListedModel).
func (a *SessionAPI) allowed(ctx context.Context, project sqlc.Project, p labPlan, pick bool) error {
	if p.subscription != "" {
		return a.subscriptionAllowed(ctx, project)
	}
	rows, err := a.q.ListProvidersOfProject(ctx, project.ID)
	if err != nil {
		return a.internal(ctx, "list project providers", err)
	}
	access := db.ProjectAccessFromRows(project, rows)
	if !db.ProjectModelAllowed(access, p.provider, p.cfg.Model) {
		return refusedChoice{huma.Error422UnprocessableEntity("the project may not use model " + p.cfg.Model + " on this provider")}
	}
	if pick {
		return checkListedModel(ctx, a.listModels, access, p.provider, p.cfg.Model)
	}
	return nil
}

// project reads the project the path names, or answers 404.
func (a *SessionAPI) project(ctx context.Context, raw string) (sqlc.Project, error) {
	var id pgtype.UUID
	if err := id.Scan(raw); err != nil || !id.Valid {
		return sqlc.Project{}, errNoSuchProject()
	}
	p, err := a.q.GetProject(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, errNoSuchProject()
	}
	if err != nil {
		return p, a.internal(ctx, "read project", err)
	}
	return p, nil
}

// session reads the session the path names, answering 404 when
// it does not exist or belongs to another project.
func (a *SessionAPI) session(ctx context.Context, projectRaw, idRaw string) (sqlc.Session, error) {
	row, err := a.projectSession(ctx, projectRaw, idRaw)
	if err != nil {
		return row, err
	}
	// A caller that passed the guard only as ReadOwn or CreateOwn reaches
	// only sessions it created. Another's answers 404, as one in
	// another project does, so its id is not confirmed.
	if OwnOnly(ctx) {
		if by, ok := actorFromContext(ctx); !ok || by != row.CreatedBy {
			return sqlc.Session{}, errNoSuchSession()
		}
	}
	return row, nil
}

// projectSession is session without the own-only check: the
// session id in the project, or 404. A route whose own variant is about
// something other than the session's creator (a request's sender,
// requestpatch.go) checks that itself.
func (a *SessionAPI) projectSession(ctx context.Context, projectRaw, idRaw string) (sqlc.Session, error) {
	var project, id pgtype.UUID
	if err := project.Scan(projectRaw); err != nil || !project.Valid {
		return sqlc.Session{}, errNoSuchSession()
	}
	if err := id.Scan(idRaw); err != nil || !id.Valid {
		return sqlc.Session{}, errNoSuchSession()
	}
	row, err := a.q.GetSession(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, errNoSuchSession()
	}
	if err != nil {
		return row, a.internal(ctx, "read session", err)
	}
	if row.ProjectID != project {
		return sqlc.Session{}, errNoSuchSession()
	}
	return row, nil
}

func errNoSuchSession() error { return huma.Error404NotFound("no such conversation") }

// List is GET /api/v1/projects/{projectID}/conversations.
func (a *SessionAPI) List(ctx context.Context, in *ListSessionsInput) (*ListConversationsOutput, error) {
	project, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	params := sqlc.ListSessionsByProjectParams{
		ProjectID: project.ID, RowLimit: in.Limit + 1, RowOffset: in.Offset,
	}
	if in.Status != "" {
		params.Status = pgtype.Text{String: in.Status, Valid: true}
	}
	params.TopLevel = in.TopLevel
	if in.Cursor != "" {
		if in.Offset != 0 {
			return nil, huma.Error422UnprocessableEntity("offset cannot be used with cursor: pass one or the other")
		}
		at, id, err := decodeSessionCursor(in.Cursor)
		if err != nil {
			return nil, huma.Error422UnprocessableEntity("cursor is not one this list returned")
		}
		params.BeforeUpdatedAt = pgtype.Timestamptz{Time: at, Valid: true}
		params.BeforeID = id
	}
	if OwnOnly(ctx) {
		// Only the caller's own sessions, filtered in SQL so the page
		// is a page of them.
		by, ok := actorFromContext(ctx)
		if !ok {
			return nil, huma.Error401Unauthorized("not signed in")
		}
		params.CreatedBy = pgtype.Text{String: by, Valid: true}
	}
	if in.Mine {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, huma.Error422UnprocessableEntity("mine is for people: a project token is never a participant", &huma.ErrorDetail{Location: "query.mine", Message: "not available to a project token"})
		}
		params.Participant = pgtype.Text{String: s.UserID, Valid: true}
	}
	// One row past the limit says whether another page exists.
	rows, err := a.q.ListSessionsByProject(ctx, params)
	if err != nil {
		return nil, a.internal(ctx, "list sessions", err)
	}
	out := &ListConversationsOutput{}
	if int32(len(rows)) > in.Limit {
		rows = rows[:in.Limit]
		last := rows[len(rows)-1]
		next := encodeSessionCursor(last.UpdatedAt.Time, last.ID)
		out.Body.NextCursor = &next
	}
	out.Body.Sessions = make([]Conversation, 0, len(rows))
	for _, r := range rows {
		c := a.fromRow(sessionOfListRow(r), a.runner.activeSession(uuidString(r.ID)))
		// IMM-2867: an idle session whose last turn failed says so, as on the Activity listing.
		c.LastTurnFailed, c.LastTurnError = lastTurnFailure(r.LastTurnEnded, r.LastTurnSuccess, r.LastTurnFailure, r.LastTurnError)
		out.Body.Sessions = append(out.Body.Sessions, c)
	}
	if err := a.countDispatchedChildren(ctx, out.Body.Sessions); err != nil {
		return nil, err
	}
	if err := a.fillBranches(ctx, out.Body.Sessions); err != nil {
		return nil, err
	}
	if err := a.fillPullRequests(ctx, out.Body.Sessions); err != nil {
		return nil, err
	}
	if err := a.fillWorkflowRuns(ctx, out.Body.Sessions); err != nil {
		return nil, err
	}
	dismissed, err := a.dismissedIDs(ctx, out.Body.Sessions)
	if err != nil {
		return nil, a.internal(ctx, "read dismissals", err)
	}
	for i := range out.Body.Sessions {
		out.Body.Sessions[i].Dismissed = dismissed[out.Body.Sessions[i].ID]
	}
	return out, nil
}

// countDispatchedChildren adds each session's direct dispatched children
// (IMM-2899) to its summary.sub_agents, which counts only the sub-agents the
// session's own harness started. A dispatched child runs in its own pod and
// emits no AgentStarted in its parent's stream, so the stored count never
// saw it; the owner reads both kinds as "the sub-agents of this session".
// One query for the whole page. A session with no summary yet keeps none.
func (a *SessionAPI) countDispatchedChildren(ctx context.Context, cs []Conversation) error {
	ids := make([]pgtype.UUID, 0, len(cs))
	for i := range cs {
		var id pgtype.UUID
		if err := id.Scan(cs[i].ID); err == nil && id.Valid && cs[i].Summary != nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := a.q.CountSessionChildren(ctx, ids)
	if err != nil {
		return a.internal(ctx, "count dispatched children", err)
	}
	n := make(map[string]int64, len(rows))
	for _, r := range rows {
		n[uuidString(r.ParentSessionID)] = r.Children
	}
	for i := range cs {
		if cs[i].Summary != nil {
			cs[i].Summary.SubAgents += int(n[cs[i].ID])
		}
	}
	return nil
}

// sessionOfListRow is the session a project listing row holds.
func sessionOfListRow(r sqlc.ListSessionsByProjectRow) sqlc.Session {
	return sqlc.Session{
		ID: r.ID, ProjectID: r.ProjectID, CreatedBy: r.CreatedBy, Title: r.Title, HarnessKind: r.HarnessKind,
		ProviderID: r.ProviderID, ProviderName: r.ProviderName, Model: r.Model, Status: r.Status, Summary: r.Summary,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Generation: r.Generation, SingleReply: r.SingleReply,
		Unattended: r.Unattended, IdempotencyKey: r.IdempotencyKey, RequestHash: r.RequestHash, ImageID: r.ImageID,
		ImageReference: r.ImageReference, ParentSessionID: r.ParentSessionID, ParentToolCallID: r.ParentToolCallID, Depth: r.Depth,
	}
}

// dismissedIDs is which of cs a person dismissed (IMM-2618): only a failed
// or interrupted one can be, so one read covers just those.
func (a *SessionAPI) dismissedIDs(ctx context.Context, cs []Conversation) (map[string]bool, error) {
	var ids []pgtype.UUID
	for _, c := range cs {
		if c.Status != SessionFailed && c.Status != SessionInterrupted {
			continue
		}
		id, err := parseUUID(c.ID)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	found, err := a.q.ListDismissedSessionIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range found {
		out[uuidString(id)] = true
	}
	return out, nil
}

// encodeSessionCursor is the opaque keyset cursor of the list: the
// updated_at and id of the last row of a page, base64url, so a client
// cannot build one by hand and a later sort change is not silently read.
func encodeSessionCursor(at time.Time, id pgtype.UUID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(at.UTC().Format(time.RFC3339Nano) + "|" + uuidString(id)))
}

// decodeSessionCursor reverses encodeSessionCursor. Any other
// string is an error.
func decodeSessionCursor(c string) (time.Time, pgtype.UUID, error) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, pgtype.UUID{}, err
	}
	stamp, id, ok := strings.Cut(string(raw), "|")
	if !ok {
		return time.Time{}, pgtype.UUID{}, errors.New("cursor has no separator")
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return time.Time{}, pgtype.UUID{}, err
	}
	var u pgtype.UUID
	if err := u.Scan(id); err != nil || !u.Valid {
		return time.Time{}, pgtype.UUID{}, errors.New("cursor id is not a uuid")
	}
	return at, u, nil
}

// Get is GET /api/v1/projects/{projectID}/conversations/{conversationID}.
// With since (IMM-2456) its messages are only those from the one with that
// prompt id on; everything else is as without it.
func (a *SessionAPI) Get(ctx context.Context, in *GetSessionInput) (*ConversationOutput, error) {
	row, err := a.session(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	return a.detailSince(ctx, row, in.Since)
}

// errUnknownSince is the 422 of a since that names no message of the
// session (IMM-2456): a mistyped prompt id or another session's.
// Not an empty list, which would read as "nothing yet" to a poll.
func errUnknownSince() error {
	return huma.Error422UnprocessableEntity("since names no message of this conversation", &huma.ErrorDetail{
		Message: "no message of this conversation has this prompt id", Location: "query.since",
	})
}

// detail is a session with its messages and, while it is in flight
// here, its live view. A session that finished wrote its messages
// before leaving the active set, so the stored ones are complete.
func (a *SessionAPI) detail(ctx context.Context, row sqlc.Session) (*ConversationOutput, error) {
	return a.detailSince(ctx, row, "")
}

// detailSince is detail with only the messages from the one whose prompt
// id is since on, or every message for an empty since (IMM-2456). The
// stored messages are cut in SQL; a run in flight here already holds its
// messages in memory, so those are cut there.
func (a *SessionAPI) detailSince(ctx context.Context, row sqlc.Session, since string) (*ConversationOutput, error) {
	out, err := a.detailMessages(ctx, row, since)
	if err != nil {
		return nil, err
	}
	// The people each message mentioned (IMM-2606).
	mentions, err := a.mentionsByMessage(ctx, row.ID)
	if err != nil {
		return nil, a.internal(ctx, "list mentions", err)
	}
	for i := range out.Body.Messages {
		out.Body.Messages[i].Mentions = mentions[out.Body.Messages[i].N]
	}
	return out, nil
}

// detailMessages is detailSince before the messages' mentions are filled in.
func (a *SessionAPI) detailMessages(ctx context.Context, row sqlc.Session, since string) (*ConversationOutput, error) {
	out := &ConversationOutput{}
	r := a.runner.activeSession(uuidString(row.ID))
	out.Body.Conversation = a.fromRow(row, r)
	branches, err := a.branchesOf(ctx, []pgtype.UUID{row.ID})
	if err != nil {
		return nil, err
	}
	out.Body.Conversation.Branch = branches[out.Body.Conversation.ID]
	prs, err := a.pullRequestsOf(ctx, []pgtype.UUID{row.ID})
	if err != nil {
		return nil, err
	}
	out.Body.Conversation.PullRequest = prs[out.Body.Conversation.ID]
	mode, capped, err := a.storedPermissionModeCapped(ctx, row.ID)
	if err != nil {
		return nil, a.internal(ctx, "read the permission mode", err)
	}
	out.Body.Conversation.PermissionMode = mode
	out.Body.Conversation.PermissionModeCapped = capped
	if by, ok := actorFromContext(ctx); ok {
		out.Body.Conversation.PermissionModeLocked = !a.mayHold(ctx, by, row.ProjectID, rulesCreatePermission)
	}
	dismissed, err := a.dismissedIDs(ctx, []Conversation{out.Body.Conversation})
	if err != nil {
		return nil, a.internal(ctx, "read dismissals", err)
	}
	out.Body.Conversation.Dismissed = dismissed[out.Body.Conversation.ID]
	out.Body.Conversation.MCPServers = a.sessionMCPServers(ctx, row, r)
	if rec, err := a.harnessCLI.Recorded(ctx, row.ID); err != nil {
		// A display field: the read goes on without it.
		a.log.Warn("session: read the harness CLI image failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("session_id", uuidString(row.ID)), zap.Error(err))
	} else {
		out.Body.Conversation.HarnessCLIImage = rec
	}
	if row.Status == SessionIdle {
		// IMM-2867: an idle session whose last turn failed says so.
		t, err := a.q.LastEndedSessionTurn(ctx, row.ID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return nil, a.internal(ctx, "read the last turn", err)
		default:
			out.Body.Conversation.LastTurnFailed, out.Body.Conversation.LastTurnError = lastTurnFailure(true, t.Success, t.Failure, t.Error)
		}
	}
	if r != nil {
		r.mu.Lock()
		out.Body.Conversation.Context, out.Body.Conversation.Compacting = r.contextFill, r.compacting.id != ""
		r.mu.Unlock()
		out.Body.Conversation.SettingsChanged = a.settingsChanged(ctx, row, r)
	}
	// The latest stored event seq, for a client to open the event stream
	// after (IMM-2467). The stored maximum, not the run's in-memory counter:
	// events still pending a write are then sent by the stream once stored,
	// never skipped.
	last, err := a.q.LastSessionEventSeq(ctx, row.ID)
	if err != nil {
		return nil, a.internal(ctx, "read the last event seq", err)
	}
	out.Body.Conversation.LastSeq = &last
	subs, err := a.q.CountSessionDescendants(ctx, row.ID)
	if err != nil {
		return nil, a.internal(ctx, "count sub-sessions", err)
	}
	out.Body.Conversation.SubSessions = &subs
	// IMM-2899: the sub-agents it dispatched count as its sub-agents.
	// The summary is a pointer, so the copy in one is the same summary.
	one := []Conversation{out.Body.Conversation}
	if err := a.countDispatchedChildren(ctx, one); err != nil {
		return nil, err
	}
	// IMM-2899: the sessions it dispatched, whether or not it is in flight here.
	kids, err := a.q.ListSessionChildren(ctx, row.ID)
	if err != nil {
		return nil, a.internal(ctx, "list dispatched children", err)
	}
	ends, err := a.q.ListSessionChildEnds(ctx, row.ID)
	if err != nil {
		return nil, a.internal(ctx, "list dispatched children's ends", err)
	}
	out.Body.Conversation.DispatchedChildren = a.dispatchedChildren(kids, ends)
	// IMM-3136: whether its repository workspace was released.
	rel, err := a.reposReleasedAt(ctx, row.ID)
	if err != nil {
		return nil, a.internal(ctx, "read the repository workspace release", err)
	}
	out.Body.Conversation.ReposReleasedAt = rel
	if out.Body.Conversation.Context == nil {
		// No reading in this launch (or none in flight here): the newest
		// stored one (IMM-2455).
		c, err := a.storedContext(ctx, row)
		if err != nil {
			return nil, err
		}
		out.Body.Conversation.Context = c
	}
	if r != nil {
		out.Body.View = r.view()
		a.graftDispatched(kids, out.Body.View)
		out.Body.Messages = r.liveMessages()
		if since != "" {
			i := slices.IndexFunc(out.Body.Messages, func(m ConversationMessage) bool { return m.PromptID == since })
			if i < 0 {
				return nil, errUnknownSince()
			}
			out.Body.Messages = out.Body.Messages[i:]
		}
		return out, nil
	}
	var rows []sqlc.SessionMessage
	if since == "" {
		rows, err = a.q.ListSessionMessages(ctx, row.ID)
	} else {
		rows, err = a.q.ListSessionMessagesSince(ctx, sqlc.ListSessionMessagesSinceParams{SessionID: row.ID, Since: since})
	}
	if err != nil {
		return nil, a.internal(ctx, "list session messages", err)
	}
	// The cursor message is always the first row, so none means since
	// names no message here.
	if since != "" && len(rows) == 0 {
		return nil, errUnknownSince()
	}
	out.Body.Messages = make([]ConversationMessage, 0, len(rows))
	for _, m := range rows {
		cm := sessionMessageFromRow(m)
		// A message is queued until the agent takes it in; on a session
		// a person or an error ended it never will be (IMM-2209).
		cm.Queued = cm.Queued && (sessionResumable(row.Status) || sessionInFlightStatus(row.Status))
		out.Body.Messages = append(out.Body.Messages, cm)
	}
	return out, nil
}

// SendMessage is POST .../conversations/{conversationID}/messages: a
// follow-up message. One sent while a turn is in flight (the first
// message's included) is accepted and queued (IMM-2017): it goes once the
// turns ahead of it complete and its provider has a free slot. So is one
// sent while another request is resuming the session here: it waits
// for the resume and queues behind its message. A message that reaches the
// session while it is stopping waits for it to end. A message to an idle or interrupted session that is no
// longer in flight here resumes it (IMM-2010): a new harness is launched on
// the same SDK session and the message is sent once it says Hello. A
// stopped or failed session is refused with 409, as is every message
// to a single-reply one (IMM-2222).
//
// The message may carry mentions (IMM-2606): people's ids. Each must be a
// member of the project (else 422), and the sender must be able to invite.
// Once the message is accepted each mentioned person who is not in the
// session is invited, and every mention is recorded on the message.
func (a *SessionAPI) SendMessage(ctx context.Context, in *SendConversationMessageInput) (*SendConversationMessageOutput, error) {
	var plan mentionPlan
	if len(in.Body.Mentions) > 0 {
		row, err := a.session(ctx, in.ProjectID, in.SessionID)
		if err != nil {
			return nil, err
		}
		if plan, err = a.checkMentions(ctx, row, in.Body.Mentions); err != nil {
			return nil, err
		}
	}
	out, err := a.sendMessage(ctx, in)
	if err == nil && !out.Body.Replayed {
		a.auditPersonalSend(ctx, in)
	}
	if err != nil || out.Body.Replayed || len(plan.ids) == 0 {
		return out, err
	}
	by, _ := actorFromContext(ctx)
	cid, _ := parseUUID(in.SessionID)
	if row, rerr := a.q.GetSession(ctx, cid); rerr == nil {
		a.applyMentions(ctx, row, out.Body.Message.N, by, plan)
	} else {
		a.log.Warn("session: read the session to apply mentions failed", zap.Error(rerr))
	}
	out.Body.Message.Mentions = plan.ids
	return out, nil
}

// sendMessage is SendMessage without the mentions.
func (a *SessionAPI) sendMessage(ctx context.Context, in *SendConversationMessageInput) (*SendConversationMessageOutput, error) {
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	if strings.TrimSpace(in.Body.Message) == "" {
		return nil, huma.Error422UnprocessableEntity("message must not be blank")
	}
	if err := checkMessageNUL(in.Body.Message); err != nil {
		return nil, err
	}
	schema, err := checkedOutputSchema(ctx, in.Body.OutputSchema)
	if err != nil {
		return nil, err
	}
	row, err := a.participantSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	// A single-reply session answers its first message only
	// (IMM-2222), whatever its status and wherever it runs: a follow-up
	// queued behind that turn would never be sent.
	if row.SingleReply {
		return nil, huma.Error409Conflict(errSingleReply.Error())
	}
	// A message to a conversation on a Claude subscription spends its owner's
	// plan: only the owner's, unless they shared it (IMM-2958).
	if err := a.checkSubscriptionSend(ctx, row, by); err != nil {
		return nil, err
	}
	temp := in.Body.Temperature
	id := uuidString(row.ID)
	// A message with an idempotency key (IMM-2218) the session already
	// holds answers that message, whatever has happened to the
	// session since (ended, stopped, failed), before any check that
	// could have changed since. The run that accepts it checks again
	// (sessionRun.keyedMessage): it alone decides.
	var k keyedSend
	if key := in.Body.IdempotencyKey; key != "" {
		k = keyedSend{key: key, hash: messageDigest(id, by, in.Body.Message, in.Body.OutputSchema, temp, in.Body.Fresh, hashAttachments(in.Body.Attachments)...)}
		if out, err := a.replayMessage(ctx, row, k); out != nil || err != nil {
			return out, err
		}
	}
	// Checked after the lookup, so a repeat replays even once the allowed
	// origins have changed; nothing is fetched for a repeat.
	reqs, err := a.attachments.checkAttachments(in.Body.Attachments)
	if err != nil {
		return nil, err
	}
	if err := a.checkMessageTemperature(ctx, row, temp); err != nil {
		return nil, err
	}
	inline, err := a.providerInline(ctx, row, len(reqs) > 0)
	if err != nil {
		return nil, err
	}
	attachments, err := a.followUpAttachments(ctx, row, inline, reqs)
	if err != nil {
		return nil, err
	}
	// Attachments fetched for a message that is then refused are deleted at
	// once, rather than when an hour old. Once a run may have taken the
	// message (taken), they are its: the request may have given up waiting
	// for the answer after the run stored the message, and the run stores
	// it later than this returns. The delete also spares any a stored
	// message names.
	sent, taken := false, false
	defer func() {
		if !sent && !taken {
			a.deleteAttachments(context.WithoutCancel(ctx), row.ID, attachments)
		}
	}()
	reread := func() error {
		var err error
		if row, err = a.q.GetSession(ctx, row.ID); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchSession()
		} else if err != nil {
			return a.internal(ctx, "read session", err)
		}
		return nil
	}
	// A few rounds: the session can move under the message (ending,
	// or being resumed by another request), and each move is waited for
	// and the message tried again.
	for range sessionSendRounds {
		if r := a.runner.activeSession(id); r != nil {
			res, handed, err := r.sendTaken(ctx, labPromptReq{text: in.Body.Message, author: by, schema: schema, temperature: temp, fresh: in.Body.Fresh, attachments: attachments, keyed: k})
			p := res.prompt
			if err == nil {
				err = res.err
			}
			// A replay or a mismatch sends nothing, so this request's
			// attachments are not the run's.
			taken = taken || (handed && res.replay == nil && !errors.Is(err, errIdempotencyMismatch))
			switch {
			case errors.Is(err, errIdempotencyMismatch):
				return nil, idempotencyMismatch()
			case err == nil && res.replay != nil:
				return a.messageReplayed(ctx, row, *res.replay), nil
			case errors.Is(err, errLabRunEnded):
				// It is ending. Once it has written its final status it may
				// be resumable, so wait for that and read it again.
				select {
				case <-r.finished:
				case <-ctx.Done():
					return nil, huma.Error503ServiceUnavailable("the conversation is still ending; try again")
				}
				if err := reread(); err != nil {
					return nil, err
				}
				continue
			case errors.Is(err, errLabPromptFailed):
				return nil, huma.Error502BadGateway("the message could not be sent, and the conversation was stopped")
			case err != nil && handed:
				// The run has the message and accepts it whether or not
				// anyone waits for the answer.
				return nil, huma.Error503ServiceUnavailable("the request ended before the conversation answered; the message may have been accepted, so read the conversation's messages before sending it again")
			case err != nil:
				return nil, huma.Error503ServiceUnavailable("the message was not sent; try again")
			}
			sent = true
			return a.messageSent(ctx, row, p, false), nil
		}
		// Another request is resuming it here: wait until its run is in
		// flight, then queue behind its message (IMM-2017).
		if ch := a.runner.resumingC(id); ch != nil {
			if a.resumeWait != nil {
				a.resumeWait()
			}
			select {
			case <-ch:
			case <-ctx.Done():
				return nil, huma.Error503ServiceUnavailable("the conversation is still starting; try again")
			}
			if err := reread(); err != nil {
				return nil, err
			}
			continue
		}
		p, replay, err := a.resume(ctx, row, in.Body.Message, by, schema, temp, in.Body.Fresh, k, attachments...)
		if replay != nil {
			return a.messageReplayed(ctx, row, *replay), nil
		}
		if errors.Is(err, errResumeBusy) {
			if err := reread(); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		sent = true
		return a.messageSent(ctx, row, p, true), nil
	}
	return nil, huma.Error409Conflict(errSessionBusy.Error())
}

// errMessageNUL refuses a NUL character in a message, which Postgres text
// cannot store: the message's insert would fail after it was accepted, and
// with it the message's idempotency key (IMM-2218).
var errMessageNUL = errors.New(`message may not contain a NUL character (\u0000)`)

// checkMessageNUL is a 422 at body.message for a message holding a NUL.
func checkMessageNUL(m string) error {
	if strings.ContainsRune(m, 0) {
		return huma.Error422UnprocessableEntity("invalid message", &huma.ErrorDetail{
			Location: "body.message", Message: errMessageNUL.Error(),
		})
	}
	return nil
}

// providerInline is what row's model takes as inline blocks as it is now
// (IMM-2718), read only when the message has attachments (need): nothing
// for a provider since deleted, whose session cannot be resumed anyway.
func (a *SessionAPI) providerInline(ctx context.Context, row sqlc.Session, need bool) (inlineSupport, error) {
	if need && row.SubscriptionID.Valid {
		// Claude takes images and PDFs; there is no provider to probe.
		return inlineSupport{images: true, pdfs: true}, nil
	}
	if !need || !row.ProviderID.Valid {
		return inlineSupport{}, nil
	}
	project, err := a.project(ctx, uuidString(row.ProjectID))
	if err != nil {
		return inlineSupport{}, err
	}
	p, err := a.plan(ctx, project.OrganizationID, LabConfig{Harness: row.HarnessKind, ProviderID: uuidString(row.ProviderID), Model: row.Model})
	if err != nil {
		return inlineSupport{}, err
	}
	return a.runner.inlineSupport(ctx, p, true), nil
}

// resumePlan is the plan of a resume of row: its provider as it is now, or its
// subscription opened again for its owner, so a login signed out or a
// subscription deleted since refuses the resume (IMM-2958).
func (a *SessionAPI) resumePlan(ctx context.Context, project sqlc.Project, row sqlc.Session) (labPlan, error) {
	if row.SubscriptionID.Valid {
		return a.subscriptionPlan(ctx, row.HarnessKind, row.CreatedBy, uuidString(row.SubscriptionID), row.Model)
	}
	return a.plan(ctx, project.OrganizationID, LabConfig{Harness: row.HarnessKind, ProviderID: uuidString(row.ProviderID), Model: row.Model})
}

// checkedOutputSchema is a request's output_schema, checked
// (checkOutputSchema): nil for an unstructured message, or a 422 naming
// body.output_schema. A request that ends while it waits for a slot to
// check its schema in is a 503.
func checkedOutputSchema(ctx context.Context, raw json.RawMessage) (*outputSchema, error) {
	s, err := checkOutputSchema(ctx, raw)
	if ctxErr := ctx.Err(); err != nil && errors.Is(err, ctxErr) {
		return nil, huma.Error503ServiceUnavailable("the server is busy checking other output schemas; try again")
	}
	if err != nil {
		return nil, huma.Error422UnprocessableEntity("invalid output_schema", &huma.ErrorDetail{
			Location: "body.output_schema", Message: err.Error(),
		})
	}
	return s, nil
}

// sessionSendRounds bounds how often SendMessage follows the
// session moving under a message before it answers 409.
const sessionSendRounds = 5

// errResumeBusy: a resume found another request resuming, or already
// having resumed, the session; SendMessage tries the message again.
var errResumeBusy = errors.New("the conversation is being resumed")

// errSessionBusy: the session kept moving under the message.
var errSessionBusy = errors.New("the conversation is busy; try again")

// messageSent logs a sent message and answers with it.
func (a *SessionAPI) messageSent(ctx context.Context, row sqlc.Session, p LabPrompt, resumed bool) *SendConversationMessageOutput {
	a.log.Info("session message sent",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.Int("n", p.N), zap.Bool("resumed", resumed))
	out := &SendConversationMessageOutput{}
	out.Body.Message = sessionMessageFromPrompt(p)
	return out
}

// resume relaunches row, a session not in flight here, with text as
// its next message (IMM-2010), after any message it holds queued
// (IMM-2209); with text empty, only those are sent. The checks are Create's, against the
// session's own harness, provider and model, so a provider deleted or
// a model no longer allowed since refuses it.
func (a *SessionAPI) resume(ctx context.Context, row sqlc.Session, text, by string, schema *outputSchema, temp *float64, fresh bool, k keyedSend, attachments ...promptAttachment) (LabPrompt, *ConversationMessage, error) {
	done, ok := a.runner.beginResume(uuidString(row.ID))
	if !ok {
		return LabPrompt{}, nil, errResumeBusy
	}
	defer done()
	if a.runner.activeSession(uuidString(row.ID)) != nil {
		// Resumed by another request since the caller looked.
		return LabPrompt{}, nil, errResumeBusy
	}
	switch {
	case sessionInFlightStatus(row.Status):
		// Not in flight or being resumed here: left running by another
		// server, as during a rollout.
		return LabPrompt{}, nil, huma.Error409Conflict(errRunningElsewhere.Error())
	case !sessionResumable(row.Status):
		return LabPrompt{}, nil, huma.Error409Conflict(errSessionEnded.Error() + " (" + row.Status + ") and cannot be resumed")
	case !a.runner.launchable():
		return LabPrompt{}, nil, huma.Error503ServiceUnavailable(errSessionsUnavailable.Error())
	case !row.ProviderID.Valid && !row.SubscriptionID.Valid:
		// A deleted subscription leaves the same row as a deleted provider
		// (ON DELETE SET NULL on both).
		return LabPrompt{}, nil, huma.Error409Conflict("the conversation's provider has been deleted (or its Claude subscription), so it cannot be resumed")
	}
	// Only the owner resumes a conversation on their subscription (IMM-2958).
	if err := checkSubscriptionResume(row, by); err != nil {
		return LabPrompt{}, nil, err
	}
	// Its catalog image still exists (IMM-2483): a deleted one is revoked.
	if err := a.checkResumeImage(ctx, row, by != ""); err != nil {
		return LabPrompt{}, nil, err
	}
	project, err := a.project(ctx, uuidString(row.ProjectID))
	if err != nil {
		return LabPrompt{}, nil, err
	}
	p, err := a.resumePlan(ctx, project, row)
	if err != nil {
		return LabPrompt{}, nil, err
	}
	// A resume launches, so it resolves the provider's addresses.
	if p, err = a.launchPlan(ctx, p); err != nil {
		return LabPrompt{}, nil, err
	}
	// And it opens the project's secrets as they are now (IMM-2461), so a
	// secret set or deleted since the last launch applies from this one.
	if p, err = a.withProjectSecrets(ctx, project.ID, p); err != nil {
		return LabPrompt{}, nil, err
	}
	// And its agent instructions (IMM-2566).
	if p, err = a.withInstructions(ctx, project.ID, project.OrganizationID, p); err != nil {
		return LabPrompt{}, nil, err
	}
	// And its egress allow-list as it and the cluster are now (IMM-2464),
	// so an entry added or removed, or a Service gone, applies from this
	// launch.
	if p, err = a.withProjectEgress(ctx, project.ID, p); err != nil {
		return LabPrompt{}, nil, err
	}
	// And its volume mounts as they are now (IMM-3030), so a volume added or
	// removed applies from this launch.
	if p, err = a.withMounts(ctx, project, p); err != nil {
		return LabPrompt{}, nil, err
	}
	// And a fresh GitHub token for its linked repositories (IMM-3004): the
	// last launch's has expired or soon will.
	p = a.withGitHubAccess(ctx, project, p)
	p = a.withIntegrations(ctx, project, p)
	// And its image's pod resources as they are now (IMM-2619), so an edit
	// applies from this launch.
	imageID := ""
	if row.ImageID.Valid {
		imageID = uuidString(row.ImageID)
	}
	if p, err = a.withImageResources(ctx, imageID, p); err != nil {
		return LabPrompt{}, nil, err
	}
	// And the project's enabled MCP servers as they are now (IMM-2675).
	p = a.withMCPServers(ctx, project.ID, mcpLaunch{starter: row.CreatedBy, unattended: row.Unattended}, p)
	// And its skills as they are now (IMM-2878).
	p = a.withSkills(ctx, project.ID, row.Unattended, p)
	if row.ParentSessionID.Valid {
		// A child relaunched: who asked for the parent's turn is not stored.
		p.mcpRequester = resumedChildRequester()
	}
	// A child launched under a launch profile comes back under it (IMM-2883):
	// relaunched without it, it would start with the full tool set and the
	// project's MCP servers. An unreadable or unknown stored profile refuses
	// the resume rather than launching wider.
	if p.profile, err = a.storedProfile(ctx, row.ID); err != nil {
		return LabPrompt{}, nil, err
	}
	// And the pod limits it was launched with (IMM-3094), over its image's.
	stored, err := a.storedResources(ctx, row.ID)
	if err != nil {
		return LabPrompt{}, nil, err
	}
	if p.resources, err = a.launchResources(ctx, row.ID, p.resources, stored, runtime.Resources{}); err != nil {
		return LabPrompt{}, nil, err
	}
	p.projectName = project.Name
	p.projectSlug = project.Slug
	if p.orgSlug, err = a.organizationSlug(ctx, project.OrganizationID); err != nil {
		return LabPrompt{}, nil, err
	}
	// A resume picks no model: the session keeps the one its create
	// checked, so the upstream list is not asked again.
	if err := a.allowed(ctx, project, p, false); err != nil {
		return LabPrompt{}, nil, err
	}
	// A live harness is looked for before the claim as well as after it.
	// The claim alone would refuse it too, but a claim bumps the
	// generation until it is given back, and a run still in flight on
	// another server whose write lands in that moment is fenced out and
	// stops, losing the message it had not stored yet, and with it the
	// message's idempotency key (IMM-2218): a retry would then send the
	// message again. A listing error refuses the resume (503) for the same
	// reason.
	switch live, err := a.runner.liveHarnesses(ctx, uuidString(row.ID)); {
	case err != nil:
		// Fail closed: a claim now could fence out a run in flight
		// elsewhere that the listing could not show.
		a.log.Warn("session: list its harnesses failed", zap.Error(err))
		return LabPrompt{}, nil, huma.Error503ServiceUnavailable("could not check for a harness still running for the conversation; try again")
	case len(live) > 0:
		a.refuseLive(ctx, row, live)
		return LabPrompt{}, nil, huma.Error409Conflict(errHarnessStillRunning.Error())
	}
	defer a.listingChanged(row.ProjectID)
	claimed, err := a.q.ResumeSession(ctx, row.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Another request (or server) resumed it, or it was deleted, first:
		// the caller reads it again.
		return LabPrompt{}, nil, errResumeBusy
	}
	if err != nil {
		return LabPrompt{}, nil, a.internal(ctx, "resume session", err)
	}
	// Put the session back as it was, generation included, when it
	// cannot be relaunched.
	unclaim := func() {
		n, err := a.q.UnclaimSession(context.WithoutCancel(ctx), sqlc.UnclaimSessionParams{
			ID: row.ID, Generation: claimed.Generation, Status: row.Status,
		})
		switch {
		case err != nil:
			a.log.Warn("session: restore unresumed session failed", zap.Error(err))
		case n == 0:
			a.log.Warn("session: unresumed session changed since its claim; left as it is")
		}
	}
	// One live harness per session (IMM-2129): refuse while the driver
	// still lists one launched for it, such as a pod whose delete failed or
	// that is still Terminating, or an old API's harness during a rollout.
	// The claim comes first, so no other resume can launch one meanwhile.
	switch live, err := a.runner.liveHarnesses(ctx, uuidString(row.ID)); {
	case err != nil:
		unclaim()
		a.log.Warn("session: list its harnesses failed", zap.Error(err))
		return LabPrompt{}, nil, huma.Error503ServiceUnavailable("could not check for a harness still running for the conversation; try again")
	case len(live) > 0:
		unclaim()
		a.refuseLive(ctx, row, live)
		return LabPrompt{}, nil, huma.Error409Conflict(errHarnessStillRunning.Error())
	}
	from := sessionResume{from: row.Status, by: by}
	if from.messages, err = a.q.ListSessionMessages(ctx, row.ID); err != nil {
		unclaim()
		return LabPrompt{}, nil, a.internal(ctx, "list session messages", err)
	}
	// A message whose key was stored since the caller looked (IMM-2218):
	// it answers that message and sends nothing new, but the launch still
	// sends what is queued.
	var replay *ConversationMessage
	if k.key != "" {
		m, found, err := storedKeyed(from.messages, k, a.runner.now())
		switch {
		case err != nil:
			unclaim()
			return LabPrompt{}, nil, idempotencyMismatch()
		case found:
			cm := maskQueued(claimed, m)
			replay, text, attachments = &cm, "", nil
			if !hasQueued(from.messages) {
				unclaim()
				return LabPrompt{}, replay, nil
			}
		}
		from.key = k
	}
	if text == "" && !hasQueued(from.messages) {
		// An automatic resume whose messages were sent or given up since
		// it was asked for (IMM-2209): a launch with nothing to send would
		// never arm its idle timer, holding a harness for good.
		unclaim()
		return LabPrompt{}, nil, errNothingQueued
	}
	if from.lastSeq, err = a.q.LastSessionEventSeq(ctx, row.ID); err != nil {
		unclaim()
		return LabPrompt{}, nil, a.internal(ctx, "read last session event", err)
	}
	if from.attachments, err = a.queuedAttachments(ctx, row.ID, from.messages); err != nil {
		unclaim()
		return LabPrompt{}, nil, a.internal(ctx, "read queued messages' attachments", err)
	}
	// A relaunch starts in Ask (IMM-2591, IMM-2579): Auto was a choice about
	// the harness that is gone, and a follow-up days later should not run
	// unwatched because of it. Before the launch, so the first prompt of the
	// new harness is held. Fails closed: a mode that cannot be reset stops
	// the relaunch.
	// The one exception is a rollout (IMM-2635): the sweep or the server's
	// own shutdown recorded end_reason rollout, so the mode is kept.
	// A person's restart (IMM-2641) records its own reason and keeps it the same way.
	from.keep = keepsPermissionMode(claimed.Summary)
	if from.keep == "" {
		if err := a.resetPermissionMode(ctx, claimed); err != nil {
			unclaim()
			return LabPrompt{}, nil, a.internal(ctx, "reset permission mode on relaunch", err)
		}
	}
	_, sent, err := a.runner.resumeMessage(claimed, p, text, schema, temp, fresh, from, attachments...)
	if err != nil {
		unclaim()
		if errors.Is(err, errSessionInFlight) {
			return LabPrompt{}, nil, errResumeBusy
		}
		if errors.Is(err, errProjectDeleting) {
			return LabPrompt{}, nil, huma.Error409Conflict(errProjectDeleting.Error())
		}
		return LabPrompt{}, nil, huma.Error503ServiceUnavailable(errSessionsUnavailable.Error())
	}
	a.log.Info("session resumed",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.String("from", row.Status))
	return sent, replay, nil
}

// refuseLive logs a resume refused for the harnesses live of row, named so
// a stuck one (a pod whose delete keeps failing) can be removed by hand: it
// blocks the resume until it is gone.
func (a *SessionAPI) refuseLive(ctx context.Context, row sqlc.Session, live []string) {
	a.log.Warn("session: resume refused; a harness of the session is still running",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.Strings("harnesses", live))
}

// errNothingQueued: an automatic resume found nothing left to send.
var errNothingQueued = errors.New("the conversation has no queued message to send")

// hasQueued is whether ms holds a message still queued, which a resume
// adopts and sends (IMM-2209).
func hasQueued(ms []sqlc.SessionMessage) bool {
	for _, m := range ms {
		if m.Queued {
			return true
		}
	}
	return false
}

// errHarnessStillRunning: a resume found a harness of the session
// still running, one this server is not driving (IMM-2129).
var errHarnessStillRunning = errors.New("an earlier harness of the conversation is still running; try again shortly")

// errRunningElsewhere: the session is running on another server.
var errRunningElsewhere = errors.New("the conversation is in flight on another server; try again shortly")

// errSingleReply: the session was started with single_reply, so it
// takes no message after its first (IMM-2222).
var errSingleReply = errors.New("the conversation is single-reply and takes no follow-up messages")

// errSessionEnded: the session is not in flight on this server
// and cannot take a message.
var errSessionEnded = errors.New("the conversation has ended")

// StopProject stops the project's sessions in flight on this server and
// waits for them (ProjectRuns), so project delete removes no storage under a
// live pod.
func (a *SessionAPI) StopProject(ctx context.Context, project string) error {
	return a.runner.StopProject(ctx, project)
}

// EndProjectDelete ends the mark StopProject set, so a project whose delete
// failed launches again (IMM-2446).
func (a *SessionAPI) EndProjectDelete(project string, deleted bool) {
	a.runner.EndProjectDelete(project, deleted)
}

// Stop is POST .../conversations/{conversationID}/stop: it stops the
// harness and waits for the session to finish, keeping its row,
// messages and events. A session the user stopped finishes stopped;
// one already ending for another reason keeps that ending. One with no run
// anywhere, stored idle or interrupted, is marked stopped (stopDormant).
// 409 errSessionEnded once it has ended for good; 409 with a "try
// again" detail while it is in flight on another server.
func (a *SessionAPI) Stop(ctx context.Context, in *SessionInput) (*ConversationOutput, error) {
	row, err := a.participantSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	r := a.runner.activeSession(uuidString(row.ID))
	if r == nil {
		stopped, run, err := a.stopDormant(ctx, row)
		if err != nil {
			return nil, err
		}
		if run == nil {
			return a.detail(ctx, stopped)
		}
		// A resume here finished while the stop waited for it: its run is
		// stopped like any other.
		r = run
	}
	r.requestStop()
	select {
	case <-r.finished:
	case <-ctx.Done():
		return nil, huma.Error503ServiceUnavailable("the conversation is still stopping; try again")
	}
	a.log.Info("session stopped by the user",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)))
	row, err = a.q.GetSession(ctx, row.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchSession()
	}
	if err != nil {
		return nil, a.internal(ctx, "read session", err)
	}
	return a.detail(ctx, row)
}

// stopDormant stops row, which has no run here (IMM-2466). An idle
// session whose harness ended (a redirect, or the API
// restarting, as a deploy does) stays stored idle so a message can resume
// it, and so does one the startup sweep marked interrupted; neither has a
// run anywhere, so Stop marks it stopped in the store, as Delete deletes
// one, and answers it. A queued or running one with no run here is in
// flight on another server (a queued run has no harness yet, so the
// listing cannot tell it from one a failed write left behind; the next
// start's sweep makes that one interrupted) and is refused with 409.
//
// It holds the session's resume mark, as Delete does, so no resume
// here launches between the checks and the write; a resume already in
// progress is waited for and its run, now here, is returned for the caller
// to stop. A resume on another server claims the row first (running, the
// next generation), and the write's status and generation fence then
// refuses whichever of the two commits second.
func (a *SessionAPI) stopDormant(ctx context.Context, row sqlc.Session) (sqlc.Session, *sessionRun, error) {
	id := uuidString(row.ID)
	done, err := a.holdResumeMark(ctx, id)
	if err != nil {
		return row, nil, err
	}
	defer done()
	if r := a.runner.activeSession(id); r != nil {
		return row, r, nil
	}
	// row was read before the mark; whatever changed it since moved its
	// status or generation, and the write's fence refuses it.
	if err := stopDormantRefusal(row.Status); err != nil {
		return row, nil, err
	}
	// The listing Delete checks (IMM-2449): a harness still up elsewhere
	// (an idle session on another server keeps its harness) means a
	// run there owns the session.
	live, err := a.runner.liveHarnesses(ctx, id)
	switch {
	case err != nil:
		a.log.Warn("session: list its harnesses failed", zap.Error(err))
		return row, nil, huma.Error503ServiceUnavailable("could not check for a harness still running for the conversation; try again")
	case len(live) > 0:
		a.log.Warn("session: stop refused; a harness of the session is still running",
			zap.String("scope", logging.ScopeAPI),
			zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("session_id", id),
			zap.Strings("harnesses", live))
		return row, nil, huma.Error409Conflict(errDeleteHarnessLive.Error())
	}
	if a.beforeDormantStop != nil {
		a.beforeDormantStop(id)
	}
	var s LabRunSummary
	if len(row.Summary) > 0 {
		if err := json.Unmarshal(row.Summary, &s); err != nil {
			a.log.Warn("session: read its summary to stop it failed", zap.Error(err))
		}
	}
	s.EndReason = LabEndStopped
	summary, err := json.Marshal(s)
	if err != nil {
		return row, nil, a.internal(ctx, "encode session summary", err)
	}
	// The write and what follows it run detached, like a delete's: a
	// request that ends after the write still unqueues its messages.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteStoreTimeout)
	defer cancel()
	defer a.listingChanged(row.ProjectID)
	written, err := a.q.StopDormantSession(sctx, sqlc.StopDormantSessionParams{
		ID: row.ID, Generation: row.Generation, Summary: summary,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// Claimed, stopped or deleted since the read.
		cur, err := a.q.GetSession(sctx, row.ID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return row, nil, errNoSuchSession()
		case err != nil:
			return row, nil, a.internal(ctx, "read session", err)
		}
		if err := stopDormantRefusal(cur.Status); err != nil {
			return cur, nil, err
		}
		return cur, nil, huma.Error409Conflict(errSessionBusy.Error())
	}
	if err != nil {
		return row, nil, a.internal(ctx, "stop session", err)
	}
	stopped := sqlc.Session(written)
	// The same statement unqueued its queued messages, as a stopped run's
	// do, so no stopped session keeps one. Attachments no message waits
	// for any more are then spent, as a stopped run deletes them. That is a
	// second statement: SessionAPI has no transaction over its store,
	// and one failing here leaves only bytes no message names, which the
	// next start's sweep (DeleteSpentSessionAttachments over every
	// session) or a delete removes.
	if _, err := a.q.DeleteSpentSessionAttachments(sctx, stopped.ID); err != nil {
		a.log.Warn("session: delete spent attachments failed", zap.Error(err))
	}
	a.runner.forgetNoHello(id)
	a.log.Info("session with no run stopped by the user",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", id),
		zap.String("was", row.Status))
	return stopped, nil, nil
}

// stopDormantRefusal is Stop's answer for a session with no run here
// stored in status, or nil for one stopDormant stops.
func stopDormantRefusal(status string) error {
	switch {
	case status == SessionIdle || status == SessionInterrupted:
		return nil
	case sessionInFlightStatus(status):
		return huma.Error409Conflict(errRunningElsewhere.Error())
	default:
		return huma.Error409Conflict(errSessionEnded.Error())
	}
}

// errNotDismissable: only a session that has ended badly can be moved
// out of the active list; an open one is stopped, a stopped one is already
// in History.
var errNotDismissable = errors.New("only a failed or interrupted conversation can be dismissed")

// Dismiss is POST .../conversations/{conversationID}/dismiss (IMM-2618): a
// person moves a failed or interrupted session from the Sessions
// dashboard's active list to History. The status stays what it was (a
// failed session is never resumable), one row records the move, and
// the move ends when the status next changes. Idempotent. 409 for any
// other status.
func (a *SessionAPI) Dismiss(ctx context.Context, in *SessionInput) (*ConversationOutput, error) {
	defer a.wakeStream(in.SessionID)
	row, err := a.session(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	if row.Status != SessionFailed && row.Status != SessionInterrupted {
		return nil, huma.Error409Conflict(errNotDismissable.Error() + " (" + row.Status + ")")
	}
	defer a.listingChanged(row.ProjectID)
	if _, err := a.q.DismissSession(ctx, row.ID); errors.Is(err, pgx.ErrNoRows) {
		// Changed or deleted since the read.
		cur, err := a.q.GetSession(ctx, row.ID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, errNoSuchSession()
		case err != nil:
			return nil, a.internal(ctx, "read session", err)
		}
		return nil, huma.Error409Conflict(errNotDismissable.Error() + " (" + cur.Status + ")")
	} else if err != nil {
		return nil, a.internal(ctx, "dismiss session", err)
	}
	return a.detail(ctx, row)
}

// Resume is POST .../conversations/{conversationID}/resume (IMM-2552): it
// reopens a session a person stopped, so it is idle again and the next
// message relaunches its harness on the same SDK session. It starts no
// harness itself: a launch with nothing to send would never arm its idle
// timer. Idempotent: a session that is already open (idle, interrupted,
// running or queued) is answered as it is, so a double click, or a caller
// that races another, gets the same 200. A failed session, and a
// single-reply one, cannot be reopened (409).
func (a *SessionAPI) Resume(ctx context.Context, in *SessionInput) (*ConversationOutput, error) {
	defer a.wakeStream(in.SessionID)
	row, err := a.participantSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	if row.Status != SessionStopped {
		if sessionResumable(row.Status) || sessionInFlightStatus(row.Status) {
			return a.detail(ctx, row)
		}
		return nil, huma.Error409Conflict(errSessionEnded.Error() + " (" + row.Status + ") and cannot be resumed")
	}
	if row.SingleReply {
		return nil, huma.Error409Conflict(errSingleReply.Error())
	}
	return a.reopenStopped(ctx, row, "")
}

// reopenStopped is Resume's write (IMM-2552), also Restart's (IMM-2641): row,
// stopped, goes back to idle with no harness, its summary's end reason set to
// reason ("" for a person's resume, which clears it; restart for a restart,
// which keeps the permission mode on the relaunch). Answers the reopened
// session, or the session as it is now when another request
// reopened, resumed or deleted it first.
func (a *SessionAPI) reopenStopped(ctx context.Context, row sqlc.Session, reason string) (*ConversationOutput, error) {
	id := uuidString(row.ID)
	done, err := a.holdResumeMark(ctx, id)
	if err != nil {
		return nil, err
	}
	defer done()
	var s LabRunSummary
	if len(row.Summary) > 0 {
		if err := json.Unmarshal(row.Summary, &s); err != nil {
			a.log.Warn("session: read its summary to reopen it failed", zap.Error(err))
		}
	}
	s.EndReason = reason
	summary, err := json.Marshal(s)
	if err != nil {
		return nil, a.internal(ctx, "encode session summary", err)
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteStoreTimeout)
	defer cancel()
	defer a.listingChanged(row.ProjectID)
	reopened, err := a.q.ReopenStoppedSession(sctx, sqlc.ReopenStoppedSessionParams{
		ID: row.ID, Generation: row.Generation, Summary: summary,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// Reopened, resumed or deleted since the read: answer what it is now.
		cur, err := a.q.GetSession(sctx, row.ID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, errNoSuchSession()
		case err != nil:
			return nil, a.internal(ctx, "read session", err)
		case cur.Status != SessionStopped:
			return a.detail(ctx, cur)
		}
		return nil, huma.Error409Conflict(errSessionBusy.Error())
	}
	if err != nil {
		return nil, a.internal(ctx, "reopen session", err)
	}
	a.log.Info("stopped session reopened",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", id))
	return a.detail(ctx, reopened)
}

// eventsPageBudget is the most serialised event bytes one Events page
// holds (IMM-2409). Tool input and output are up to 16 KiB each, so a page of
// 1000 events could otherwise reach tens of MiB. A page stops adding events
// once it has passed this, and always holds at least one. A var so tests can
// lower it.
var eventsPageBudget = 2 << 20

// eventEnvelopeBytes is what one event adds to a page beyond its stored JSON
// (seq, received_at, kind and the punctuation), counted so the budget bounds
// the response and not just the payloads.
const eventEnvelopeBytes = 128

// Events is GET .../conversations/{conversationID}/events: the stored
// events after a seq, paged by seq, and cut at eventsPageBudget.
func (a *SessionAPI) Events(ctx context.Context, in *ListSessionEventsInput) (*ListConversationEventsOutput, error) {
	row, err := a.session(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	if in.BeforeSeq > 0 || in.WindowSeconds > 0 {
		return a.eventsBefore(ctx, row.ID, in)
	}
	rows, err := a.q.ListSessionEventsAfter(ctx, sqlc.ListSessionEventsAfterParams{
		SessionID: row.ID, After: in.AfterSeq, RowLimit: in.Limit,
	})
	if err != nil {
		return nil, a.internal(ctx, "list session events", err)
	}
	out := &ListConversationEventsOutput{}
	out.Body.NextAfterSeq = in.AfterSeq
	out.Body.Events = make([]LabEvent, 0, len(rows))
	size := 0
	for i, r := range rows {
		size += len(r.Event) + eventEnvelopeBytes
		// Stop before the event that would pass the budget, but never
		// return an empty page when there are events: the client could not
		// advance.
		if i > 0 && size > eventsPageBudget {
			out.Body.HasMore = true
			break
		}
		ev, err := labEventOf(r)
		if err != nil {
			return nil, a.internal(ctx, "decode session event", err)
		}
		out.Body.Events = append(out.Body.Events, ev)
		out.Body.NextAfterSeq = r.Seq
	}
	if int32(len(rows)) == in.Limit {
		out.Body.HasMore = true
	}
	return out, nil
}

// eventsBefore is Events in its backward form (IMM-2585): one stretch of
// history before a seq, as a time window anchored on the newest event there,
// capped by count, returned oldest first. It is cut at eventsPageBudget from
// the oldest end, so what a client has is always the newest of the stretch
// and the next request (before_seq = the oldest returned) continues from it.
func (a *SessionAPI) eventsBefore(ctx context.Context, id pgtype.UUID, in *ListSessionEventsInput) (*ListConversationEventsOutput, error) {
	if in.BeforeSeq <= 0 || in.WindowSeconds <= 0 {
		return nil, huma.Error400BadRequest("before_seq and window_seconds are used together, both above 0")
	}
	if in.AfterSeq != 0 {
		return nil, huma.Error400BadRequest("after_seq and before_seq cannot be used together")
	}
	rows, err := a.q.ListSessionEventsBefore(ctx, sqlc.ListSessionEventsBeforeParams{
		SessionID: id, BeforeSeq: in.BeforeSeq, WindowSeconds: int64(in.WindowSeconds), RowLimit: in.Limit,
	})
	if err != nil {
		return nil, a.internal(ctx, "list session events before", err)
	}
	out := &ListConversationEventsOutput{}
	out.Body.Events = make([]LabEvent, 0, len(rows))
	// rows are newest first: keep from the newest while the budget holds,
	// but always at least one, so a client can always step back.
	size, kept := 0, 0
	for i, r := range rows {
		size += len(r.Event) + eventEnvelopeBytes
		if i > 0 && size > eventsPageBudget {
			break
		}
		kept = i + 1
	}
	for i := kept - 1; i >= 0; i-- {
		ev, err := labEventOf(rows[i])
		if err != nil {
			return nil, a.internal(ctx, "decode session event", err)
		}
		out.Body.Events = append(out.Body.Events, ev)
	}
	if kept > 0 {
		out.Body.NextAfterSeq = rows[0].Seq
		older, err := a.q.SessionHasEventsBefore(ctx, sqlc.SessionHasEventsBeforeParams{SessionID: id, BeforeSeq: rows[kept-1].Seq})
		if err != nil {
			return nil, a.internal(ctx, "check for older session events", err)
		}
		out.Body.HasOlder = older
	}
	return out, nil
}

// internal logs err and returns a generic 500.
func (a *SessionAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("conversations failed; try again")
}

// liveMessages is the messages sent so far.
func (r *sessionRun) liveMessages() []ConversationMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append(make([]ConversationMessage, 0, len(r.priorMessages)+len(r.prompts)), r.priorMessages...)
	for _, p := range r.prompts {
		out = append(out, sessionMessageFromPrompt(p.api()))
	}
	return out
}

// live is the status and summary as of now. The stored row lags them by up
// to one flush.
func (r *sessionRun) live() (string, *LabRunSummary) {
	r.mu.Lock()
	defer r.mu.Unlock()
	status := SessionIdle
	// A single-reply run is never idle (IMM-2222): between its turn
	// completing and finish writing stopped it is stopping, not waiting.
	if r.inFlight || r.singleReply {
		status = SessionRunning
		// Its next turn waits for a slot of its provider (IMM-2413).
		if r.waitingSlot {
			status = SessionQueued
		}
	}
	var s LabRunSummary
	if err := json.Unmarshal(r.summaryJSONLocked(), &s); err != nil {
		return status, nil
	}
	return status, &s
}

// startingNow reports whether the run's turn is in flight but its harness
// has not said Hello yet (IMM-2722): the live status is running (not queued
// for a slot, not waiting at the launch gate) and no harness has connected.
// It reads false once the first Hello arrives, and for a run that is idle,
// queued or still in line for its launch.
func (r *sessionRun) startingNow() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return (r.inFlight || r.singleReply) && !r.waitingSlot && !r.launchWaiting && !r.helloed
}

// view is the live agent tree, scrubbed, or nil before the harness has
// launched.
func (r *sessionRun) view() *LabView {
	r.mu.Lock()
	sess := r.session
	r.mu.Unlock()
	if sess == nil {
		return nil
	}
	lv := labViewFrom(sess.View(), r.projectRulesHeld())
	lv.Stopping, _ = r.stoppingNow()
	withHeldDeadlines(lv.Roots, r.c.heldTimeout)
	scrubViewNested(lv.Roots, r.scrub)
	enc, err := json.Marshal(lv)
	if err != nil {
		return nil
	}
	var out LabView
	if err := json.Unmarshal(r.scrub.json(enc), &out); err != nil {
		return nil
	}
	return &out
}

// withHeldDeadlines sets each listed permission request's and question's
// ExpiresAt, when the timeout decides it (IMM-2012, IMM-2177), children
// included.
func withHeldDeadlines(as []LabAgent, timeout time.Duration) {
	for i := range as {
		for j := range as[i].PermissionRequests {
			p := &as[i].PermissionRequests[j]
			if d := heldCallDeadline(p.listedAt, timeout); !d.IsZero() {
				p.ExpiresAt = &d
			}
		}
		for j := range as[i].QuestionRequests {
			q := &as[i].QuestionRequests[j]
			if d := heldCallDeadline(q.listedAt, timeout); !d.IsZero() {
				q.ExpiresAt = &d
			}
		}
		withHeldDeadlines(as[i].Children, timeout)
	}
}

// sessionFromRow converts a row. live, when set, is the session
// in flight here: its status and summary are shown instead of the stored
// ones.
func sessionFromRow(r sqlc.Session, live *sessionRun) Conversation {
	out := Conversation{
		ID: uuidString(r.ID), ProjectID: uuidString(r.ProjectID), CreatedBy: r.CreatedBy, Title: r.Title,
		Harness: r.HarnessKind, ProviderName: r.ProviderName, Model: r.Model, Status: r.Status,
		SingleReply: r.SingleReply, CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time, Unattended: r.Unattended,
	}
	if r.ProviderID.Valid {
		pid := uuidString(r.ProviderID)
		out.ProviderID = &pid
	}
	if r.SubscriptionID.Valid {
		sid := uuidString(r.SubscriptionID)
		out.SubscriptionID = &sid
	}
	if r.ImageID.Valid {
		iid := uuidString(r.ImageID)
		out.ImageID, out.ImageReference = &iid, r.ImageReference
	}
	if r.ParentSessionID.Valid {
		parent := uuidString(r.ParentSessionID)
		out.ParentSessionID = &parent
		if r.ParentToolCallID.Valid && r.ParentToolCallID.String != "" {
			tc := r.ParentToolCallID.String
			out.ParentToolCallID = &tc
		}
	}
	var s *LabRunSummary
	if live != nil {
		out.Status, s = live.live()
		out.Starting = live.startingNow()
	} else if r.Summary != nil {
		var stored LabRunSummary
		if err := json.Unmarshal(r.Summary, &stored); err == nil {
			s = &stored
		}
	}
	if s != nil {
		out.Summary = sessionSummaryFrom(*s)
	}
	return out
}

// sessionSummaryFrom is the API form of the summary the runner stores
// (LabRunSummary JSON, from labCounter). The cap reasons
// cannot end a session, so they are not part of its enum.
func sessionSummaryFrom(s LabRunSummary) *ConversationSummary {
	out := &ConversationSummary{
		WallTimeMS: s.WallTimeMS, TotalTimeMS: s.TotalTimeMS, Messages: s.Prompts, Turns: s.Turns,
		ToolCalls: s.ToolCalls, SubAgents: s.SubAgents, ErrorCount: s.ErrorCount, Errors: s.Errors,
		FinalAnswer: s.FinalAnswer, Events: s.Events, EndReason: s.EndReason,
	}
	if out.Errors == nil {
		out.Errors = []string{}
	}
	return out
}

// sessionMessageFromRow converts a stored message.
func sessionMessageFromRow(m sqlc.SessionMessage) ConversationMessage {
	cm := ConversationMessage{
		N: int(m.N), PromptID: m.PromptID, Message: m.Prompt, SentAt: m.SentAt.Time, TurnID: m.TurnID, CreatedBy: m.CreatedBy,
		OutputSchema: m.OutputSchema, StructuredOutput: m.StructuredOutput, Error: m.Error, Failure: m.Failure,
		Reply: m.Reply, Queued: m.Queued && !m.CompletedAt.Valid, Fresh: m.Fresh,
		Attachments: apiAttachments(attachmentsFromJSON(m.Attachments)),
	}
	if m.ConsumedAt.Valid {
		t := m.ConsumedAt.Time
		cm.ConsumedAt = &t
	}
	if m.Temperature.Valid {
		t := m.Temperature.Float64
		cm.Temperature = &t
	}
	if m.CompletedAt.Valid {
		t := m.CompletedAt.Time
		cm.CompletedAt = &t
	}
	if m.Success.Valid {
		ok := m.Success.Bool
		cm.Success = &ok
	}
	return cm
}

func sessionMessageFromPrompt(p LabPrompt) ConversationMessage {
	return ConversationMessage{
		N: p.N, PromptID: p.PromptID, Message: p.Prompt, SentAt: p.SentAt, TurnID: p.TurnID,
		CompletedAt: p.CompletedAt, Success: p.Success, CreatedBy: p.author, Queued: p.Queued,
		OutputSchema: p.outputSchema, StructuredOutput: p.structured, Error: p.turnError, Failure: p.failure,
		Reply: p.reply, ConsumedAt: nonZeroTime(p.consumedAt), Temperature: p.temperature, Fresh: p.fresh, Attachments: apiAttachments(p.attachments),
	}
}

// nonZeroTime is &t, or nil for the zero time.
func nonZeroTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// Conversation is one session as the API shows it. It never carries a
// credential.
//
// The Go names Conversation, ConversationMessage, ConversationSummary,
// ConversationAttachment, ConversationContext and the Conversation*Input and
// Output types that carry a body are OpenAPI schema names (the document names
// a schema after its Go type), so renaming them changes ui/openapi.json. They
// keep their names until IMM-2666 removes the old /conversations routes.
type Conversation struct {
	ID             string               `json:"id" format:"uuid"`
	ProjectID      string               `json:"project_id" format:"uuid"`
	CreatedBy      string               `json:"created_by" doc:"Who started it: the OIDC subject of a user, or token:<name> for a project token."`
	Title          string               `json:"title"`
	Harness        string               `json:"harness" doc:"The harness kind."`
	ProviderID     *string              `json:"provider_id" format:"uuid" doc:"Null once the provider has been deleted, and for a conversation on a Claude subscription."`
	SubscriptionID *string              `json:"subscription_id,omitempty" required:"false" format:"uuid" doc:"The Claude subscription the conversation runs on (IMM-2958). Absent for a conversation on a provider, and once the subscription has been deleted (the conversation then cannot be resumed)."`
	ProviderName   string               `json:"provider_name" doc:"The provider's name when the session started."`
	Model          string               `json:"model"`
	Status         string               `json:"status" enum:"running,queued,idle,failed,interrupted,stopped" doc:"running while a message's turn is in flight; queued while the session is running but its next turn waits for a slot of its provider (the provider's concurrency_limit, IMM-2413); idle between turns, and after a harness ended between turns, a harness that stopped responding between turns, or a server shutdown between turns; stopped when the user stopped it; interrupted when the server stopped mid-turn; failed otherwise. A message to an idle or interrupted session resumes it."`
	Summary        *ConversationSummary `json:"summary" doc:"So far while in flight, final once it has ended. Null before the first status write."`
	SingleReply    bool                 `json:"single_reply,omitempty" required:"false" doc:"Absent unless true. Started with single_reply (IMM-2222): it stops itself once its first message's turn completes, and refuses every follow-up with 409."`
	CreatedAt      time.Time            `json:"created_at"`
	UpdatedAt      time.Time            `json:"updated_at" doc:"When the status last changed; the list is ordered by it."`
	// IMM-2217.
	// IMM-2455.
	Context    *ConversationContext `json:"context,omitempty" required:"false" doc:"How full the session's context was at the latest reading (IMM-2455): the harness reads it after each turn of the root agent and after each compaction, so it lags a turn that is running. On the session read only (absent from the list), and absent when no reading was ever received (a harness that does not report it, or no turn yet). The readings are also context_usage events on the event stream."`
	Starting   bool                 `json:"starting,omitempty" required:"false" doc:"Absent unless true (IMM-2722): the session's turn is in flight (status running) but its harness has not connected yet (pod scheduling, image pull, harness start). The status stays running; lists show Starting. Only for a session in flight on this server. A launch whose harness never connects fails the session (end_reason no_hello)."`
	Compacting bool                 `json:"compacting,omitempty" required:"false" doc:"Absent unless true: a compaction asked for with POST .../compact is running (IMM-2455). Messages sent meanwhile wait and go once it is over. On the session read only."`
	// IMM-2467.
	LastSeq *int64 `json:"last_seq,omitempty" required:"false" doc:"The highest seq of the session's stored events, 0 when it has none (IMM-2467). On the session read only, with since as without it. A client that follows the event stream opens it with after_seq set to this, instead of replaying the history; an event stored after the read is still sent, since the stream sends every stored event after its cursor. Absent from the list, and from a server older than this field."`
	// IMM-2952.
	Branch string `json:"branch,omitempty" required:"false" doc:"The git branch the session's workspace is on, as its harness last reported it (IMM-2952, at start, on a workspace change and after each tool call). Absent when it has none or has not reported: not a repository, a repository with no commit yet, a detached HEAD, a harness that does not report one, or a session that never started. A dispatched child reports its own worktree's branch (huddle/<id>). Never a ref other than a local branch; at most 255 bytes. The same value on the project listing, the session read and the Activity listing."`
	// IMM-2954.
	WorkflowRun *SessionWorkflowRun `json:"workflow_run,omitempty" required:"false" doc:"IMM-3173. Present on the project listing only, for a session that is a step of a workflow run, and only when the caller holds WorkflowRuns: Read in the project; absent otherwise, so a caller who cannot read runs sees an ordinary session."`
	PullRequest *SessionPullRequest `json:"pull_request,omitempty" required:"false" doc:"IMM-2954. The GitHub pull request for the session: the one its agent reported (the URL of a tool's output, for a repository the project links) or else the open one whose head branch is the session's branch in a linked repository. Its state arrives by webhook from the Huddle GitHub App, so it is only as fresh as the last delivery and is absent for a repository that is not linked or a pull request opened before it was. The same value on the project listing, the session read and the Activity listing."`
	// IMM-2483.
	ImageID        *string `json:"image_id,omitempty" required:"false" format:"uuid" doc:"The catalog image the session runs (IMM-2483), as its create chose it or the project's default. Absent on a session started before images could be chosen, which runs the stock image. Kept after the image is removed from the project or the catalog."`
	ImageReference string  `json:"image_reference,omitempty" required:"false" doc:"The image reference the session runs (IMM-2483): for a catalog image, the reference its first launch ran, which every resume runs again; for the stock image, the stock image's current reference (the deploy's), which is what each launch runs, so it changes with a deploy. Absent when image_id is."`
	// IMM-3087.
	HarnessCLIImage string `json:"harness_cli_image,omitempty" required:"false" doc:"The harness CLI image the session's first launch injected into its catalog image (IMM-3087, IMM-3112, digest-pinned); every resume injects the same one. Absent for a session on the stock image, which carries its own harness. On the session read only."`
	// IMM-2928.
	PermissionModeCapped bool   `json:"permission_mode_capped,omitempty" required:"false" doc:"Absent unless true, on the session read only (IMM-2928). The session started in ask because the default that applied to it (auto or accept_edits) is more than its creator may hold (PermissionRules: Create), not because the default was ask. Cleared by any later change of the mode."`
	PermissionModeLocked bool   `json:"permission_mode_locked,omitempty" required:"false" doc:"Absent unless true, on the session read only (IMM-2928). The caller lacks PermissionRules: Create in the project, so a switch to auto or accept_edits would be refused: a client offers only ask. Advisory; the API decides."`
	PermissionMode       string `json:"permission_mode,omitempty" required:"false" enum:"ask,accept_edits,auto" doc:"ask, accept_edits (file edits inside the working directory run without a prompt, IMM-2579) or auto (IMM-2581): in auto every tool call the agent is held on is allowed at once, recorded as allowed by Auto mode. On the session read only (absent from the list). Set with PUT .../permission-mode."`
	SettingsChanged      bool   `json:"settings_changed,omitempty" required:"false" doc:"Absent unless true (IMM-2641). A project secret, the project's or its organization's agent instructions, the project's network rules (allow-list, custom CIDRs, internet access) or the session's image resources changed after the running harness launched, so it still runs on the old ones: Restart (POST .../restart) applies them. Only on the session read of a session whose harness runs on this server; the next launch of any other reads everything as it is. Compared by recorded change time, never by value."`
	Dismissed            bool   `json:"dismissed,omitempty" required:"false" doc:"Absent unless true (IMM-2618). A person moved this failed or interrupted session to History with POST .../dismiss, so the Sessions dashboard's active list no longer shows it. Ends when its status next changes. On the session read and its list."`
	// IMM-2899.
	ParentSessionID  *string `json:"parent_session_id,omitempty" required:"false" format:"uuid" doc:"The session that started this one (IMM-2899): this is a sub-agent it dispatched with dispatch_agent, which runs in its own pod but is shown inside its parent, so a client nests it there and a direct link to it can say whose it is. Absent on a session a person or token started. On the session read and its list."`
	ParentToolCallID *string `json:"parent_tool_call_id,omitempty" required:"false" doc:"With parent_session_id (IMM-2899): the parent's dispatch_agent tool call that started this one, which is where a client opens it from. Absent on a root session, and on a child whose starter recorded none."`
	// IMM-3136.
	ReposReleasedAt *time.Time `json:"repos_released_at,omitempty" required:"false" doc:"IMM-3136. When the session's repository workspace (/repos) was released because nothing used it for HUDDLE_SESSIONS_REPOS_RETENTION (a day by default; ten minutes once the session is stopped or failed). Work in it that was not pushed is lost, and a resume starts from a fresh clone, which clears this. Absent when the workspace was not released. On the session read only (absent from the list)."`

	// IMM-2899.
	DispatchedChildren []DispatchedChild `json:"dispatched_children,omitempty" required:"false" nullable:"false" doc:"The sub-agents this session dispatched with dispatch_agent (IMM-2899), oldest first, direct children only, whether or not this session is in flight here: view only holds them while it is. A client opens one from the dispatch_agent tool call named by parent_tool_call_id, so a finished parent's sub-agents stay reachable. Absent when it dispatched none. On the session read only (absent from the list)."`
	// IMM-2653.
	SubSessions *int64 `json:"sub_sessions,omitempty" required:"false" doc:"How many sessions are below this one (IMM-2653): the sub-agents it dispatched into their own pods and theirs, to any depth, which deleting this session deletes with it (IMM-2652). 0 for a session with none. On the session read only (absent from the list): the Sessions UI's delete confirmation says \"This also deletes N sub-sessions\" from it."`
	// IMM-2678.
	MCPServers []ConversationMCPServer `json:"mcp_servers,omitempty" required:"false" nullable:"false" doc:"The MCP servers the session has (IMM-2678), each with its status now: the ones its running harness launched with, or, for a session not running on this server, the ones its next launch will list. Absent when it has none and for an unattended session. On the session read only (absent from the list)."`
	// IMM-2867.
	LastTurnFailed bool   `json:"last_turn_failed,omitempty" required:"false" doc:"Absent unless true (IMM-2867). The session is idle and its latest completed turn failed: it did not succeed and was not a person's stop or cancel (failure stopped, cancelled or turn_interrupted). A later turn that succeeds clears it. The session is still resumable: the next message runs a new turn."`
	LastTurnError  string `json:"last_turn_error,omitempty" required:"false" doc:"With last_turn_failed, why that turn failed: its stored error, redacted when it was stored, at most 500 characters. Absent when the turn recorded none."`
	Unattended     bool   `json:"unattended" doc:"The session runs unattended, as asked at create: its harness offers the model no tools, MCP servers, sub-agents or skills, and never asks a person. A turn whose agent attempts a tool anyway, or whose harness asks a person, fails with failure unattended_tool. Fixed for the session's life."`
}

// DispatchedChild is one sub-agent a session dispatched (IMM-2899).
type DispatchedChild struct {
	ID               string     `json:"id" format:"uuid" doc:"The child's session id: its own events are read from that session."`
	Name             string     `json:"name" doc:"The child's title, the agent type it was dispatched as."`
	Status           string     `json:"status" enum:"running,queued,idle,failed,interrupted,stopped" doc:"The child session's status."`
	ParentToolCallID string     `json:"parent_tool_call_id,omitempty" required:"false" doc:"The parent's dispatch_agent tool call that started it; absent when its starter recorded none."`
	EndedAt          *time.Time `json:"ended_at,omitempty" required:"false" doc:"When the child ended, stopped or failed (IMM-3115); absent while it has not. An ended child is deleted HUDDLE_SESSIONS_CHILD_RETENTION after this (an hour by default), and is then no longer listed."`
}

// ConversationSummary is what a session did, counted from its events.
type ConversationSummary struct {
	WallTimeMS  int64    `json:"wall_time_ms" doc:"For each message sent, from it being accepted (or the launch starting, for one a resume sends) to its turn completing (or the session ending), in milliseconds, with the time messages overlap counted once (a message folded into a running turn adds only what it extends the turn by, IMM-2209). A message that waited for a provider slot counts that time; one never sent counts nothing."`
	TotalTimeMS int64    `json:"total_time_ms" doc:"From the session starting to now, or to its end, in milliseconds."`
	Messages    int      `json:"messages" doc:"Messages accepted, queued ones and ones never sent included."`
	Turns       int      `json:"turns" doc:"Turns completed: distinct turn ids among the TurnCompleted events, so messages folded into one turn count it once (IMM-2209)."`
	ToolCalls   int      `json:"tool_calls" doc:"ToolStarted events."`
	SubAgents   int      `json:"sub_agents" doc:"AgentStarted events with a parent agent."`
	ErrorCount  int      `json:"error_count" doc:"Every error seen; errors lists at most the first 50."`
	Errors      []string `json:"errors" nullable:"false"`
	FinalAnswer string   `json:"final_answer" doc:"The root agent's last message."`
	Events      int64    `json:"events" doc:"Events received."`
	EndReason   string   `json:"end_reason" enum:",stopped,idle_timeout,deadline,interrupted,lost,run_cap,no_hello,out_of_memory,rollout,restart" doc:"What ended the harness, once something has: stopped (the user, or a single-reply session's own stop), idle_timeout (legacy: no longer written since IMM-2638; stored rows carry it), interrupted (a single-reply session the server's shutdown ended before its turn completed, which ends failed), lost (the harness stopped responding and was stopped: failed mid-turn, idle between turns; IMM-2201), run_cap (work for a message ran past its provider's run_cap_seconds and was stopped, failed; IMM-2201), no_hello (a new session's harness did not say Hello within the start deadline plus a minute, failed; IMM-2201), out_of_memory (the harness's container was killed for using more than its memory limit, OOMKilled; the summary's errors say so; IMM-2619), rollout (the server's restart ended it: the startup sweep marked it interrupted, or the server shutting down stopped it; a relaunch then keeps the permission mode; IMM-2635), or restart (a person restarted the session with POST .../restart so the next launch reads the current secrets and settings; a relaunch then keeps the permission mode; IMM-2641). deadline is only on sessions stored before IMM-2201 removed the 2-hour max run. Empty while in flight and for any other ending."`
}

// ConversationMessage is one message sent in a session.
type ConversationMessage struct {
	N           int        `json:"n" doc:"1-based position in the session."`
	PromptID    string     `json:"prompt_id" doc:"The prompt id the harness was sent, conv-<session id>-<n>."`
	Message     string     `json:"message" doc:"The message as sent: the user's prompt text, not the agent's answer (that is reply)."`
	SentAt      time.Time  `json:"sent_at"`
	TurnID      string     `json:"turn_id" doc:"The harness's turn for this message, stored when the turn starts; messages folded into one turn share its id. Unique within the session for a harness that says so (IMM-2209) and opaque: never parse it. Empty on an ended session means the message never reached the harness."`
	CompletedAt *time.Time `json:"completed_at" doc:"When its turn completed; null while in flight or if it never did."`
	Success     *bool      `json:"success" doc:"Whether its turn succeeded; null until it completes."`
	CreatedBy   string     `json:"created_by" doc:"Who sent it: a user's OIDC subject, or token:<name> for a project token. Empty for a message stored before this was recorded."`
	Queued      bool       `json:"queued" doc:"True until the agent has taken the message in (IMM-2209): while it waits for a free slot under its provider's concurrency limit, and once sent while the agent works on the turn before it. A message sent while a turn is running goes to the harness at once; the agent folds it into that turn between tool rounds, or runs it as the next turn. A queued message is never dropped by a lost harness between turns or a server restart, and nothing times it out by age: the session resumes on its own to send it. Only a session a person stopped, or one that failed, leaves it unsent, and then it is false. consumed_at says when it was taken in."`
	ConsumedAt  *time.Time `json:"consumed_at" doc:"When the agent took the message in (IMM-2209): just before the turn that answers it, or mid-turn for a message folded into a running turn, which marks where in the stream the agent picked it up. Null while queued, for a message that never reached the agent, and for one stored before this was recorded. sent_at stays when it was sent."`
	// IMM-2191.
	OutputSchema     json.RawMessage `json:"output_schema" doc:"The JSON Schema the message asked its reply to match, as sent (compacted); null for an unstructured message."`
	StructuredOutput json.RawMessage `json:"structured_output" doc:"The turn's structured reply, a JSON value the harness's SDK held to output_schema (Huddle bounds and carries it, but does not check it against the schema), once a structured message's turn has succeeded; null otherwise (always null for an unstructured message). The value is agent output: treat it as data."`
	Error            string          `json:"error" doc:"Why the turn failed, once it has; empty while it is open, when it succeeded, and for a message stored before this was recorded."`
	Failure          string          `json:"failure" enum:",structured_output_retries,structured_output_invalid,unattended_tool,stopped,interrupted,turn_interrupted,cancelled" doc:"Why the message's turn failed, when a client can act on it: structured_output_retries (the model could not produce a reply matching output_schema within the SDK's retries) or structured_output_invalid (the harness gave no structured reply, does not support structured output, or gave one that is unreadable, over 256 KiB or holds a NUL character, or that fails the schema's regular expressions, which the harness checks after the reply, so the SDK cannot retry on them), for a structured message; unattended_tool (in an unattended session, the agent attempted a tool or the harness asked a person; IMM-2217), for any message; stopped (a person stopped the session) or interrupted (the server ended the harness: a restart, a newer launch, a harness that stopped responding, or its provider's run cap) when a stop cut the turn off, turn_interrupted (the turn was cut short on request while the harness kept running; IMM-2026), or cancelled (a person cancelled the turn with cancel turn while the harness kept running; IMM-2452; the stored turn_completed event names who and when), for any message. A message whose turn was cut off is not run again itself; send now (IMM-2026) cuts a running turn this way. Empty otherwise; error says more."`
	// IMM-2219.
	Temperature *float64 `json:"temperature" doc:"The sampling temperature the message was sent with; null for the provider's default."`
	// IMM-2221.
	Fresh bool `json:"fresh" doc:"Whether the message asked for a fresh turn (IMM-2221): its turn saw none of the session's earlier turns, only this message and the session's own setup (system prompt, tools, model). The next message that is not fresh continues the session as it stood before, so it does not see this message or its reply either."`
	// IMM-2212.
	// IMM-2220.
	Attachments []ConversationAttachment `json:"attachments,omitempty" required:"false" doc:"The message's attachments, in order, as fetched when the message was accepted: each one's URL without its query string, its name, its types and its size. Absent for a message without any."`
	// IMM-2606.
	Mentions []string `json:"mentions,omitempty" required:"false" doc:"The people the message mentioned (IMM-2606): ids. Absent for a message that mentioned no one."`
	Reply    string   `json:"reply" doc:"The agent's answer to this message, once its turn has succeeded: the text of the root agent's last message in the turn (a sub-agent's text never counts). Empty while the turn is open, when it failed, when it ended with no text, and for a message stored before this was recorded. A structured message keeps its value in structured_output; reply is whatever text the model sent with it. A message folded into a running turn gets that turn's reply, and a structured one that turn's structured_output: messages folded into one turn share one answer. At most 256 KiB (longer text is cut, ending in ...), with any NUL character dropped; the full text stays on the message events. It is agent output: treat it as data."`
}

// CreateConversationInput is the request of POST .../conversations.
type CreateConversationInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Body      struct {
		ProviderID     string `json:"provider_id,omitempty" required:"false" maxLength:"200" doc:"The provider's id or its name (names are unique). A value that parses as a uuid is taken as an id. An unknown name is refused as an unknown id is. Omit it (or send it empty) for the project's default provider; GET .../providers lists the choices."`
		SubscriptionID string `json:"subscription_id,omitempty" required:"false" format:"uuid" doc:"Run the conversation on your own Claude subscription (IMM-2958) instead of a provider: the id of one of your active subscriptions (GET /me/subscriptions). Needs model, a Claude model (an alias such as sonnet or opus, or a name starting claude-). Not with provider_id. Another user's id is 404 and one that is not signed in is 409. A project that restricts its providers to a list with no Anthropic provider in it refuses this with 409 (ask a project manager to allow one); a project with no restriction allows it. The subscription's login is used as it is, never replaced by an API key. Only you can resume the conversation, and other participants can message it only if you share it (PUT .../subscription-share)."`
		Model          string `json:"model,omitempty" required:"false" maxLength:"200" doc:"Must be allowed by the provider and by the project's allowed_providers. Required with provider_id. Omitted with provider_id omitted too, the project's default model; sent alone, a model on the project's default provider. Either needs a project default, or the answer is 422."`
		Harness        string `json:"harness,omitempty" required:"false" enum:"claude-agent-sdk" doc:"Default claude-agent-sdk."`
		Message        string `json:"message" minLength:"1" maxLength:"100000" doc:"The first message, sent once the harness says Hello."`
		Title          string `json:"title,omitempty" required:"false" maxLength:"200"`
		// IMM-2218.
		IdempotencyKey string `json:"idempotency_key,omitempty" required:"false" minLength:"1" maxLength:"255" pattern:"^[!-~]+$" doc:"Optional (IMM-2218). 1 to 255 printable ASCII characters, no space (so no NUL or control character). Kept for 7 days, then a new key. Unique per caller in the project: a repeat of this create with the key answers the first one's session and first message as they are now, with replayed true, and starts nothing. The same key with a different request (any field: sender, message, harness, provider_id, model, title, single_reply, unattended, output_schema, temperature, image_id, goal, attachments) is 422; an attachment counts by its URL without the query string, its media_type and its name, so a re-signed URL replays. A repeat while another server has not yet stored the first message waits up to 10 s, then 409 (try again). If that session ended without storing its first message, the repeat is 410 with idempotency_key_lost at body.idempotency_key: the message is never sent again; use a new key."`
		// SingleReply stops the session once the first message's turn
		// completes (IMM-2222).
		SingleReply bool `json:"single_reply,omitempty" required:"false" doc:"Stop the session once this first message's turn completes, success or failure, after its turn_completed event and reply are stored, as POST .../stop does, so it ends stopped and its harness is freed. Every follow-up message is refused with 409. Default false."`
		// PermissionMode is the session's starting mode (IMM-2928).
		PermissionMode string `json:"permission_mode,omitempty" required:"false" enum:"ask,accept_edits,auto" doc:"The permission mode the session starts in (IMM-2928). Omit it for the effective default: the project's own default, else its organization's, else the install's, else ask (GET .../permission-mode shows which). A mode named here wins over every default, including ask over an inherited auto. accept_edits and auto also need PermissionRules: Create in the project, as turning them on later does, so a project token can name only ask (403 otherwise); a session a project token creates always starts in ask and never takes a default. The mode is audited like a later change (kind permission_mode)."`
		// Unattended runs the session with no tools and nobody asked
		// (IMM-2217).
		Unattended bool `json:"unattended,omitempty" required:"false" doc:"Run the session unattended (IMM-2217), for prompts that carry untrusted text: its harness offers the model no tools (no built-in tool, MCP server, sub-agent or skill), takes each message as written (no slash commands or @path expansion), and never asks a person, so no permission_requested or question_asked is ever raised. The model answers from the message alone. Structured replies (output_schema) work: the StructuredOutput reply tool stays offered with no other tool, as measured against the real bundled CLI 2.1.322 (Agent SDK 0.3.322) on 2026-11-15 (IMM-2224; see docs/sessions.md, Unattended sessions). A turn whose agent attempts a tool anyway, or whose harness asks a person, fails with failure unattended_tool. Fixed for the session's life: every later message runs the same way. Default false."`
		// OutputSchema asks for a structured reply to the first message.
		OutputSchema json.RawMessage `json:"output_schema,omitempty" required:"false" doc:"A JSON Schema object the reply must match (IMM-2191). Absent or null: an unstructured message, as before. At most 64 KiB and 32 levels deep, and it must compile as JSON Schema (draft 2020-12 unless its $schema names another draft); it may refer only to itself (no remote or file $ref); each regular expression (pattern values and patternProperties keys, at most 32 of at most 256 bytes) must be in the syntax RE2 and ECMA-262 share, with the same meaning in both (so the dot and the space classes are refused); and in a schema with one, a $ref may not reach into oneOf, if, then, else, not, patternProperties, additionalProperties or unevaluatedProperties. Otherwise the answer is 422. The turn's value is the message's structured_output, and on the turn_completed event."`
		// Temperature is the turn's sampling temperature (IMM-2219).
		Temperature *float64 `json:"temperature,omitempty" required:"false" minimum:"0" maximum:"2" doc:"The sampling temperature for this message's turn (IMM-2219): the turn's main model calls are made with it (other calls, such as a title, are not promised it). Absent: the provider's default, as before. 0 to 2 on ollama and openai_compatible. Refused on an anthropic_api_key provider, whose Claude models take no temperature (use output_schema for repeatable answers). Out of range, on Anthropic, or on a harness that cannot honour it, is 422 naming body.temperature. A per-turn sampling hint only: Huddle still chooses the model."`
		// Attachments are the message's attachments, by reference (IMM-2220).
		// ImageID is the harness image it runs (IMM-2483).
		ImageID string `json:"image_id,omitempty" required:"false" maxLength:"64" doc:"The catalog image the session's harness runs (IMM-2483), one the project allows: GET .../images lists them. Omit it (or send it empty) for the project's default image. Kept for the session's life: every resume runs the image its first launch ran, even after the image is removed from the project or its catalog reference changes; the stock image runs the deploy's current stock harness on each launch. An image the project does not allow (removed from it, or never allowed) is 422 naming body.image_id."`
		// Goal is the session's goal from its start (IMM-3057).
		Goal        *GoalInput        `json:"goal,omitempty" required:"false" doc:"The session's goal from the start (IMM-3057): an objective and free-text criteria that say it is done, as PUT .../goal takes them and checked the same way (422 naming body.goal.objective or body.goal.criteria). Omit it for a session with none; set, edit or clear it later with PUT and DELETE .../goal."`
		Attachments []AttachmentInput `json:"attachments,omitempty" required:"false" nullable:"false" doc:"Files for this message, of any type, by URL (IMM-2220): at most 20, each fetched once, when the message is accepted, from an origin the server allows (HUDDLE_ATTACHMENT_ORIGINS), each at most 20 MiB and all of them at most 32 MiB. The server sniffs each one's type: an image (PNG, JPEG, WebP, GIF) or a PDF of at most 3750000 bytes goes to the model as a content block after the text when the provider's inline_attachments is true; every other attachment is written as a file into the session's working directory, at attachments/<prompt_id>/<sanitised name>, and named in a note appended to the message. A URL on an origin not allowed, too many, too large, a bad name or a media_type that disagrees with image or PDF bytes is 422, and nothing on an origin not allowed is ever fetched; a host that cannot be reached or answers 5xx is 502. A message with attachments is never folded into a running turn: it waits for its own. A URL's query string is never stored, logged or shown."`
	}
}

// ConversationCreatedOutput is the response of POST .../conversations.
type ConversationCreatedOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Conversation Conversation `json:"conversation" doc:"Running; the first message is sent once the harness says Hello."`
		// IMM-2198.
		Message ConversationMessage `json:"message" doc:"The first message as stored, n 1, with the prompt_id its turn will carry; queued until the harness says Hello. Poll the session or its events for the turn."`
		// IMM-2218.
		Replayed bool `json:"replayed,omitempty" required:"false" doc:"Absent unless true: the request repeated an earlier create's idempotency_key, so this is that create's session and first message as they are now, and nothing was started."`
	}
}

// ListSessionsInput is the request of GET .../conversations.
type ListSessionsInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Limit     int32  `query:"limit" default:"50" minimum:"1" maximum:"200"`
	Offset    int32  `query:"offset" default:"0" minimum:"0" doc:"Skips rows by position. Kept for existing callers; rows updated between pages can repeat or be skipped, so page with cursor instead. A non-zero offset with cursor is a 422."`
	Status    string `query:"status" enum:"running,queued,idle,stopped,failed,interrupted" required:"false" doc:"Only sessions whose stored status is this one. Omit for every status."`
	TopLevel  bool   `query:"top_level" doc:"Only sessions no parent started (IMM-2899): a sub-agent dispatched with dispatch_agent runs as a session of its own but belongs inside its parent, so a client that nests it there lists with top_level. Filtered in SQL before the page is cut. Default false, which lists every session, children included (each carries parent_session_id)."`
	Mine      bool   `query:"mine" doc:"Only the caller's own sessions (IMM-2606): the ones they started and the ones they joined. Filtered in SQL before the page is cut. A project token is refused with 422: a token is never a participant. Default false."`
	Cursor    string `query:"cursor" required:"false" doc:"The next_cursor of the previous page, to continue after its last row. Omit for the first page. Opaque; a value this list did not return is a 422. A row whose updated_at moves while it sits on a later page can be skipped by the walk (never repeated); a non-zero offset with cursor is a 422."`
}

// ListConversationsOutput is the response of GET .../conversations.
type ListConversationsOutput struct {
	Body struct {
		Sessions   []Conversation `json:"conversations" nullable:"false" doc:"Newest first, by updated_at."`
		NextCursor *string        `json:"next_cursor,omitempty" doc:"Present when more rows follow: pass it as cursor to get the next page. Absent on the last page."`
	}
}

// SessionInput names one session of one project.
type SessionInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Session id."`
}

// GetSessionInput is the request of GET .../{conversationID}.
type GetSessionInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Session id."`
	// IMM-2456.
	Since string `query:"since" required:"false" maxLength:"255" doc:"A message's prompt_id (as SendMessage returns it): only the messages from that one on, in order, are returned, so a poll for one turn's reply does not read the whole history. Every other field is as without it. A prompt_id that names no message of this session (another session's, say) is 422, never an empty list. Omit for every message. A server older than this parameter ignores it and returns every message."`
}

// ConversationOutput is the response of GET .../{conversationID} and of
// POST .../{conversationID}/stop.
type ConversationOutput struct {
	Body struct {
		Conversation Conversation          `json:"conversation"`
		Messages     []ConversationMessage `json:"messages" nullable:"false" doc:"Every message sent, in order, with its turn id; with since, only those from that message on."`
		View         *LabView              `json:"view" doc:"The live agent tree while the session is in flight on this server; null otherwise."`
	}
}

// SendConversationMessageInput is the request of POST .../messages.
type SendConversationMessageInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Session id."`
	Body      struct {
		Message string `json:"message" minLength:"1" maxLength:"100000"`
		// IMM-2606.
		Mentions []string `json:"mentions,omitempty" required:"false" nullable:"false" maxItems:"20" doc:"The people the message @mentions (IMM-2606): their ids, as GET .../participants returns them, at most 20. Each must be a member of the project (a project token cannot mention: 422), and the sender must be a participant or a Project Manager. Once the message is accepted, each mentioned person who has no row in the session is invited (one who left or dismissed is only recorded, not asked again; an explicit invite asks again), with this message shown on their invitation; a participant is recorded as mentioned, for a notification. A mention of the sender is ignored. The message answers them back as mentions, and so does the session."`
		// IMM-2218.
		IdempotencyKey string `json:"idempotency_key,omitempty" required:"false" minLength:"1" maxLength:"255" pattern:"^[!-~]+$" doc:"Optional (IMM-2218). 1 to 255 printable ASCII characters, no space (so no NUL or control character). Kept for 7 days, then a new key. Unique in the session: a repeat of this message with the key answers the first one's message as it is now, with replayed true, and sends nothing, whatever the session's status. The same key with a different request (sender, message, output_schema, temperature, fresh, attachments) is 422; an attachment counts by its URL without the query string, its media_type and its name, so a re-signed URL replays. A repeat that reaches a server while the session is in flight on another is the usual 409 (try again shortly)."`
		// OutputSchema asks for a structured reply to the message.
		OutputSchema json.RawMessage `json:"output_schema,omitempty" required:"false" doc:"A JSON Schema object the reply must match (IMM-2191). Absent or null: an unstructured message, as before. At most 64 KiB and 32 levels deep, and it must compile as JSON Schema (draft 2020-12 unless its $schema names another draft); it may refer only to itself (no remote or file $ref); each regular expression (pattern values and patternProperties keys, at most 32 of at most 256 bytes) must be in the syntax RE2 and ECMA-262 share, with the same meaning in both (so the dot and the space classes are refused); and in a schema with one, a $ref may not reach into oneOf, if, then, else, not, patternProperties, additionalProperties or unevaluatedProperties. Otherwise the answer is 422. The turn's value is the message's structured_output, and on the turn_completed event."`
		// Temperature is the turn's sampling temperature (IMM-2219).
		Temperature *float64 `json:"temperature,omitempty" required:"false" minimum:"0" maximum:"2" doc:"The sampling temperature for this message's turn (IMM-2219): the turn's main model calls are made with it (other calls, such as a title, are not promised it). Absent: the provider's default, as before. 0 to 2 on ollama and openai_compatible. Refused on an anthropic_api_key provider, whose Claude models take no temperature (use output_schema for repeatable answers). Out of range, on Anthropic, or on a harness that cannot honour it, is 422 naming body.temperature. A per-turn sampling hint only: Huddle still chooses the model."`
		// Fresh runs the message's turn with none of the earlier turns (IMM-2221).
		Fresh bool `json:"fresh,omitempty" required:"false" doc:"Run this message's turn with none of the session's earlier turns (IMM-2221): the agent sees only this message and the session's own setup (system prompt, tools, model), as in a new session, while the session and its harness stay up. It is a side turn: the next message that is not fresh continues the session as it stood before, without this message or its reply, and every fresh message is fresh on its own. A fresh message is never folded into a running turn: it waits for the turn before it to finish, and so does the next message that is not fresh. It works with output_schema and in an unattended session. Absent or false: the turn continues the session, as before. A harness that does not support fresh turns stops the session before the message is sent rather than run it with the history."`
		// Attachments are the message's attachments, by reference (IMM-2220).
		Attachments []AttachmentInput `json:"attachments,omitempty" required:"false" nullable:"false" doc:"Files for this message, of any type, by URL (IMM-2220): at most 20, each fetched once, when the message is accepted, from an origin the server allows (HUDDLE_ATTACHMENT_ORIGINS), each at most 20 MiB and all of them at most 32 MiB. The server sniffs each one's type: an image (PNG, JPEG, WebP, GIF) or a PDF of at most 3750000 bytes goes to the model as a content block after the text when the provider's inline_attachments is true; every other attachment is written as a file into the session's working directory, at attachments/<prompt_id>/<sanitised name>, and named in a note appended to the message. A URL on an origin not allowed, too many, too large, a bad name or a media_type that disagrees with image or PDF bytes is 422, and nothing on an origin not allowed is ever fetched; a host that cannot be reached or answers 5xx is 502. A message with attachments is never folded into a running turn: it waits for its own. A URL's query string is never stored, logged or shown."`
	}
}

// SendConversationMessageOutput is the response of POST .../messages.
type SendConversationMessageOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Message ConversationMessage `json:"message" doc:"The message as sent; poll the session or its events for the turn."`
		// IMM-2218.
		Replayed bool `json:"replayed,omitempty" required:"false" doc:"Absent unless true: the request repeated an earlier message's idempotency_key, so this is that message as it is now, and nothing was sent."`
	}
}

// ListSessionEventsInput is the request of GET .../events.
type ListSessionEventsInput struct {
	ProjectID     string `path:"projectID" doc:"The project's id or its slug."`
	SessionID     string `path:"conversationID" format:"uuid" doc:"Session id."`
	AfterSeq      int64  `query:"after_seq" default:"0" minimum:"0" doc:"Return the events after this seq; 0 for the first page."`
	Limit         int32  `query:"limit" default:"500" minimum:"1" maximum:"1000"`
	BeforeSeq     int64  `query:"before_seq" default:"0" minimum:"0" doc:"IMM-2585: return the stretch of history before this seq instead of the page after after_seq: the events within window_seconds of the newest event before this seq (at most limit of them), oldest first. An idle gap is skipped, since the stretch is measured from the newest event stored before this seq. Heartbeat events are not history (IMM-2830): they are neither returned nor counted for the anchor or has_older, so a session left running for hours still opens on its last messages. Needs window_seconds; not with after_seq. 0 for the forward page."`
	WindowSeconds int32  `query:"window_seconds" default:"0" minimum:"0" maximum:"604800" doc:"With before_seq: the length of the stretch, in seconds."`
}

// ListConversationEventsOutput is the response of GET .../events.
type ListConversationEventsOutput struct {
	Body struct {
		Events       []LabEvent `json:"events" nullable:"false" doc:"In seq order, oldest first also with before_seq."`
		NextAfterSeq int64      `json:"next_after_seq" doc:"The after_seq of the next page: the last seq returned, or the request's after_seq when there was none. With before_seq: the newest seq returned, 0 when none."`
		HasOlder     bool       `json:"has_older,omitempty" required:"false" doc:"With before_seq only: true when an event other than a heartbeat is stored before the oldest one returned. Page back with before_seq set to that oldest seq."`
		HasMore      bool       `json:"has_more" doc:"True when more stored events may follow: the page was cut at the 2 MiB size budget or holds limit events. Page again from next_after_seq."`
	}
}

// endedByRollout reports whether a session's stored summary records that
// a rollout ended it (end_reason rollout, IMM-2635). An unreadable or absent
// summary is not a rollout: the mode resets.
func endedByRollout(summary []byte) bool {
	if len(summary) == 0 {
		return false
	}
	var s struct {
		EndReason string `json:"end_reason"`
	}
	if json.Unmarshal(summary, &s) != nil {
		return false
	}
	return s.EndReason == SessionEndRollout
}

// keepsPermissionMode is the recorded end reason that lets a relaunch keep
// the stored permission mode, or "" when it must reset: rollout (IMM-2635) or
// restart (IMM-2641), read from the summary and never inferred.
func keepsPermissionMode(summary []byte) string {
	if len(summary) == 0 {
		return ""
	}
	var s struct {
		EndReason string `json:"end_reason"`
	}
	if json.Unmarshal(summary, &s) != nil {
		return ""
	}
	// infra_killed and out_of_memory (IMM-3202) end a session interrupted, the
	// way a restart does, so the mode survives; an OOM that failed the session
	// is not resumable, so keeping it there changes nothing.
	switch s.EndReason {
	case SessionEndRollout, SessionEndRestart, SessionEndInfraKilled, SessionEndOutOfMemory:
		return s.EndReason
	}
	return ""
}

// resetPermissionMode puts the session back in Ask mode for a relaunch,
// audited as "session <id>: auto -> ask" by "relaunch" when it was in
// Auto, and a no-op write otherwise.
func (a *SessionAPI) resetPermissionMode(ctx context.Context, row sqlc.Session) error {
	auditID, err := newUUID()
	if err != nil {
		return err
	}
	_, err = a.q.SetSessionPermissionMode(ctx, sqlc.SetSessionPermissionModeParams{
		SessionID: row.ID, Mode: PermissionModeAsk, SetBy: permissionModeRelaunch, Actor: permissionModeRelaunch, AuditID: auditID, ProjectID: row.ProjectID,
		Subject: "conversation " + uuidString(row.ID),
	})
	return err
}

// WithMCPServers has every session launch list the project's enabled MCP
// servers in its launch config (HUDDLE_MCP_SERVERS, IMM-2675).
func (a *SessionAPI) WithMCPServers(names func(ctx context.Context, project pgtype.UUID) ([]string, error)) *SessionAPI {
	a.mcpServers = names
	return a
}

// WithMCPToolSelections has every session launch carry the project's choice
// of tools per MCP server (MCPToolsEnv, IMM-2870).
func (a *SessionAPI) WithMCPToolSelections(sel func(ctx context.Context, project pgtype.UUID) (map[string][]string, error)) *SessionAPI {
	a.mcpTools = sel
	return a
}

// withMCPServers is p with the project's enabled MCP servers as its launch
// config, and the starter's personal ones when the launch may have them
// (launchMCPNames). A list that cannot be read launches the session with none
// and logs: MCP never blocks a launch (epic IMM-2672). launchSession drops the
// list for an unattended session, which a child inherits from its parent.
func (a *SessionAPI) withMCPServers(ctx context.Context, project pgtype.UUID, l mcpLaunch, p labPlan) labPlan {
	if a.mcpServers == nil {
		return p
	}
	names, notices, owner, err := a.launchMCPNames(ctx, project, l)
	if err != nil {
		a.log.Warn("session: read the project's MCP servers failed", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("project_id", uuidString(project)), zap.Error(err))
		return p
	}
	p.mcpServers, p.mcpNotices, p.mcpOwner = names, notices, owner
	p.mcpLaunch = l
	if a.mcpTools != nil {
		// A selection that cannot be read launches without one: the proxy
		// still reads it on every list and call, so nothing unselected runs.
		sel, err := a.mcpTools(ctx, project)
		if err != nil {
			a.log.Warn("session: read the project's MCP tool selections failed", zap.String("request_id", RequestIDFromContext(ctx)),
				zap.String("project_id", uuidString(project)), zap.Error(err))
		} else {
			p.mcpTools = sel
		}
	}
	return p
}
