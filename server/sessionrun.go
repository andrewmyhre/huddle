package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/andrewmyhre/huddle/agentdocs"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/settings"
	"github.com/andrewmyhre/huddle/skills"
	"github.com/andrewmyhre/huddle/volumes"
)

// A session (IMM-2009) is a harness session that belongs to a
// project. It launches through the hub, with a prompt queue, event storage, scrubbing and shutdown, but with the project's own
// volumes mounted (runtime.Spec{ProjectID: <project id>, Scratch: false},
// so the kube driver mounts project-<id>-files and project-<id>-sessions)
// and with no turn, tool-call or provider-error caps (the harness lab, which
// had them, was removed by IMM-2560). The idle timeout and the overall
// deadline were removed too (IMM-2638).
//
// Its row in sessions moves running -> idle -> running ... as turns
// start and complete: running while a turn is in flight, idle between turns
// while the harness waits for the next message. A session the idle
// timeout or the deadline shuts down, or that the server's shutdown stops
// between turns, ends idle as well, so it can be resumed later (IMM-2010). One stopped by
// the user, or whose run's own context is cancelled (not the server's),
// ends stopped (IMM-2156); one the server stops mid-turn interrupted; and
// any other ending (the harness dying mid-turn, a cut-off event stream, a
// failed prompt, the deadline mid-turn) failed.
//
// The parts that are not storage-specific are kept in shared files rather
// than here: LabLauncher and LabSession, labPlan (built from LabEnv),
// labScrubber, labCounter (the summary), labEventKind and the run errors.
//
// Resume (IMM-2010). Every launch of a session hands the harness
// HUDDLE_SESSION_ID, the session's own id, so every container launched
// for one session runs the same SDK session. The project's sessions
// claim is the harness's CLAUDE_CONFIG_DIR (the kube driver mounts it at
// /sessions and sets it), where the SDK keeps its transcripts, keyed by the
// working directory (the files claim at /workspace, also fixed), so a later
// container finds the transcripts an earlier one wrote. The harness resumes
// the session when its transcript is there and starts it under that id
// otherwise (harnesses/claude/src/session.ts). A message to an idle or
// interrupted session that is not in flight relaunches it
// (resumeSession): its messages and event seqs continue after the
// stored ones, its summary carries the stored one forward, and the message
// is sent once the new harness says Hello.
//
// One live harness per session (IMM-2129). Two guards keep a second
// harness from writing the session's SDK transcript or its rows:
//
//   - The launch generation. The row's generation goes up with every claim
//     (ResumeSession) and every sweep to interrupted, and a run keeps
//     the generation it was launched under (sessionRun.gen). Every one
//     of its writes, its status, its messages and its events, is fenced on
//     it, so a superseded run (an old API still finishing during a rollout
//     after the new one resumed the session) can neither overwrite the
//     newer run's status nor take its event seqs. A run that finds itself
//     superseded stops its harness.
//   - The harness check. A resume refuses (409, try again) while the driver
//     still lists a harness launched for the session that has not
//     terminated: a pod whose delete failed or that is still Terminating,
//     or the harness of an old API during a rollout (liveHarnesses).

// Session statuses, as the sessions CHECK constraint lists them.
const (
	SessionRunning     = "running"
	SessionQueued      = "queued"
	SessionIdle        = "idle"
	SessionFailed      = "failed"
	SessionInterrupted = "interrupted"
	SessionStopped     = "stopped"
)

// sessionInFlightStatus reports whether a stored status says a run
// owns the session's harness: running, or queued (IMM-2413), which is
// running with its next turn waiting for a slot of its provider. Neither
// can be resumed, and with no run here another server holds it.
func sessionInFlightStatus(status string) bool {
	return status == SessionRunning || status == SessionQueued
}

// SessionEndInterrupted is the end reason of a single-reply
// session the server's shutdown ended before its turn completed
// (IMM-2222). It ends failed rather than interrupted, since it can never be
// resumed.
const SessionEndInterrupted = "interrupted"

// The end reasons of a session's own liveness rules (IMM-2201).
const (
	// SessionEndLost: the harness stopped responding (its live view
	// read lost for the runner's lostTimeout) and was stopped. Mid-turn the
	// session fails; between turns it ends idle.
	SessionEndLost = "lost"
	// SessionEndRunCap: a turn ran past its provider's run cap
	// (run_cap_seconds) and the session was stopped, failed.
	SessionEndRunCap = "run_cap"
	// SessionEndOutOfMemory: the harness's container was killed for
	// using more memory than its limit (the kube exit "OOMKilled", exit
	// 137), at any point in the session (IMM-2619). The summary's
	// errors say so in words, and the session ends failed unless it was
	// between turns, as for any other exit.
	SessionEndOutOfMemory = "out_of_memory"
	// SessionEndInfraKilled: the cluster stopped the harness (the pod was
	// evicted, OOM-killed, SIGKILLed or lost with its node) after it said
	// Hello, and nothing of the agent's own made it fail (IMM-3202). The
	// session ends interrupted, resumable by the next message.
	SessionEndInfraKilled = "infra_killed"
	// SessionEndNoHello: a first launch's harness did not say Hello
	// within the Hello wait and was stopped; the session failed.
	SessionEndNoHello = "no_hello"
	// SessionEndRollout: the server's own restart ended the
	// session's harness (IMM-2635): the startup sweep marked it
	// interrupted (MarkRunningSessionsInterrupted writes it into the
	// summary), or the server shutting down stopped its run. It is the
	// recorded cause a relaunch reads to keep the permission mode, so it is
	// never inferred from timing. An idle timeout, a crash, an OOM and a
	// person's stop each have their own reason, and a relaunch after any of
	// them starts in Ask.
	SessionEndRollout = "rollout"
	// SessionEndRestart: a person restarted the session (IMM-2641): its
	// harness was stopped on purpose so the next launch reads the project's
	// secrets, instructions, image resources and network rules as they are
	// now. Recorded by POST .../restart, like rollout it is the cause a
	// relaunch reads to keep the permission mode, never inferred. A plain
	// stop followed by a resume writes stopped and clears it, so it resets.
	SessionEndRestart = "restart"
)

// sessionStore is the storage a session runner writes through.
// *sqlc.Queries satisfies it; a test uses a fake.
//
// Every write but the sweep is fenced on the run's generation: an append or
// an insert that stores nothing, and a status write with no rows, mean the
// run has been superseded (or the session deleted).
type sessionStore interface {
	AppendSessionEvents(ctx context.Context, arg sqlc.AppendSessionEventsParams) (int64, error)
	InsertSessionMessage(ctx context.Context, arg sqlc.InsertSessionMessageParams) (int64, error)
	StartSessionMessage(ctx context.Context, arg sqlc.StartSessionMessageParams) (int64, error)
	CompleteSessionMessage(ctx context.Context, arg sqlc.CompleteSessionMessageParams) (int64, error)
	SetSessionStatus(ctx context.Context, arg sqlc.SetSessionStatusParams) (sqlc.Session, error)
	MarkRunningSessionsInterrupted(ctx context.Context) (int64, error)
	// IMM-2209.
	ConsumeSessionMessage(ctx context.Context, arg sqlc.ConsumeSessionMessageParams) (int64, error)
	UnqueueSessionMessages(ctx context.Context, arg sqlc.UnqueueSessionMessagesParams) (int64, error)
	ListSessionsWithQueuedMessages(ctx context.Context) ([]pgtype.UUID, error)
	// IMM-2417.
	ListProjectPermissionRules(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ProjectPermissionRule, error)
	// IMM-2907: the effective rules a run is given, and a project's organization.
	ListEffectivePermissionRules(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListEffectivePermissionRulesRow, error)
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	// IMM-2581: a run reads its session's mode (permissionmode.go).
	GetSessionPermissionMode(ctx context.Context, sessionID pgtype.UUID) (sqlc.SessionPermissionMode, error)
	// IMM-2220.
	DeleteSpentSessionAttachments(ctx context.Context, sessionID pgtype.UUID) (int64, error)
	// IMM-2025.
	SetSessionMessagePriority(ctx context.Context, arg sqlc.SetSessionMessagePriorityParams) (int64, error)
	// IMM-2952: the git branch the harness reports (sessionbranch.go).
	SetSessionBranch(ctx context.Context, arg sqlc.SetSessionBranchParams) (int64, error)
	// IMM-2954, githubpullrequests.go: the pull request a tool's output named.
	SetSessionPullRequest(ctx context.Context, arg sqlc.SetSessionPullRequestParams) (int64, error)
}

// sessionRunner owns the sessions in flight on this server. The
// HTTP handlers (IMM-2107) start sessions and reach them through it.
type sessionRunner struct {
	// caps knows what each model takes as input (IMM-2718); nil falls
	// back to the provider's inline_attachments override.
	caps *ProviderAPI
	// subscriptions marks a subscription signed out when its login fails
	// during a run (IMM-2958); nil records nothing.
	subscriptions SubscriptionLauncher
	// deleting counts, per project, the deletes under way (IMM-2446): while
	// one is, launchSession refuses a launch in the project and a run
	// still waiting to launch ends instead of launching. Guarded by mu.
	deleting map[string]int
	// deleted are the last maxDeletedProjects projects whose delete finished,
	// oldest first in deletedOrder: a project id is a uuid and is never
	// reused, so a launch whose plan was built before the delete and
	// registers after it must still be refused (IMM-2446). A launch can only
	// trail its delete by seconds, so a bounded window is enough, and it
	// costs no database read under mu. Guarded by mu.
	deleted      map[string]struct{}
	deletedOrder []string
	// rulesMu orders reads and sends of a project's permission rules
	// (permissionrules.go).
	rulesMu sync.Mutex
	// mcpPushMu orders the recompute and push of the MCP servers (IMM-2774).
	mcpPushMu sync.Mutex
	// mcpPushWait overrides mcpPushTimeout when set (a test).
	mcpPushWait time.Duration
	// egressPushMu orders the push of a project's network rules (IMM-2771).
	egressPushMu sync.Mutex
	// egressRunBound overrides egressRunTimeout: a test seam.
	egressRunBound time.Duration
	// afterLaunch, when set, runs once a run's harness is launched, before
	// any prompt: SessionAPI.catchUpNetwork (IMM-2771).
	afterLaunch func(ctx context.Context, r *sessionRun)
	// loadGoal reads a session's goal for its launch (IMM-3058); nil reads
	// none. goalOutcome records the agent's outcome (RecordGoalOutcome).
	loadGoal    func(ctx context.Context, id pgtype.UUID) (*SessionGoal, error)
	goalOutcome func(ctx context.Context, id pgtype.UUID, expected time.Time, status, text, by string) error
	// harnessCLI is the harness CLI image a launch of a session injects
	// (IMM-3087, HarnessInjector.ImageFor): "" for none. Nil injects none.
	harnessCLI func(ctx context.Context, row sqlc.Session) (string, error)
	// goalProposal stores a goal the agent proposes (IMM-3060).
	goalProposal func(ctx context.Context, id pgtype.UUID, objective, criteria, note, by string) error
	store        sessionStore
	log          *zap.Logger
	// names reads the user directory for a message's sender (IMM-2023); nil
	// sends the text as it is.
	names userNameLookup
	// acceptHook, when set, runs in a run's drive loop after it accepts a
	// follow-up and before it answers the request: a test seam.
	acceptHook func()

	// The bounds and clocks, as the harness lab had them, and fields for the same
	// reason: a test controls them.
	now func() time.Time
	// repoQuotaText words the notice of a launch whose repository workspace
	// the storage quota refused (IMM-3136); nil words none.
	repoQuotaText func() string
	// There is no max run (IMM-2201): a session's harness runs for as
	// long as it is alive. lostTimeout is how long its live view may read
	// lost (no message, heartbeats included, for the hub's liveness
	// timeout) before the harness is stopped as one that stopped
	// responding, and lostCheck how often the view is read for it.
	lostTimeout time.Duration
	lostCheck   time.Duration
	// runCapUnit is what one second of a provider's run_cap_seconds is:
	// time.Second, shorter in a test.
	runCapUnit time.Duration
	// compactDeadline is how long a compaction a person asked for may go
	// without its FINISHED before the run ends it (IMM-2455), and
	// compactTimer starts that wait; compactExpiryHook, when set, runs in
	// the drive loop after it handled an expiry (tests).
	compactDeadline   time.Duration
	compactTimer      func(time.Duration) (<-chan time.Time, func() bool)
	compactExpiryHook func()
	// dispatchHook and cancelKickHook, when set, run in the drive loop (tests,
	// IMM-2786): dispatchHook at the two points of a dispatch where a cancel
	// can land ("select": before the next unsent message is chosen; "send":
	// after it is marked sent, before it goes to the harness), cancelKickHook
	// after a cancel's kick was handled.
	dispatchHook   atomic.Pointer[func(r *sessionRun, stage string)]
	cancelKickHook atomic.Pointer[func(r *sessionRun)]
	stopTimeout    time.Duration
	flushEvery     time.Duration
	// heldTimeout is how long a held call (a permission prompt or a
	// question) may go unanswered before it is decided for nobody (IMM-2012,
	// IMM-2177, heldcalls.go).
	heldTimeout time.Duration
	// permissionModeSweepEvery is how often a run looks for prompts its
	// session's Auto mode allows (IMM-2581, permissionmode.go); zero is
	// defaultPermissionModeSweepEvery.
	permissionModeSweepEvery time.Duration

	// slots enforce each provider's concurrency limit on turns (IMM-2017),
	// shared with the lab (NewSessionAPI).
	slots *providerSlots

	// launchChild starts the child session of a harness's dispatch
	// request (IMM-2653, sessiondispatch.go); the API sets it. Nil: a
	// dispatch request is answered with an error. dispatchLimits are the
	// caps (zero fields are the defaults) and reserved the children being
	// created, both read under mu.
	launchChild childLauncher
	// afterBackgroundCheck is a test hook: it runs in startBackground after
	// the late cancel check, before the child is marked as watched. Nil outside tests.
	afterBackgroundCheck func(r *sessionRun, requestID string)
	// deliverSubagent hands a finished background child's result to its
	// parent session as a new prompt (IMM-3096, SessionAPI.deliverSubagentResult);
	// the API sets it. Nil: nothing is delivered. subagentDeliveryDelay is the
	// wait between attempts (zero: the default).
	deliverSubagent       func(ctx context.Context, parentID, childID, text string) error
	subagentDeliveryDelay time.Duration
	// subagentUndelivered records that a child's result was not delivered, so
	// the child sweep keeps its session, the only copy of the reply (IMM-3115,
	// SessionAPI.markResultUndelivered); the API sets it. Nil: nothing is
	// recorded.
	subagentUndelivered func(ctx context.Context, childID string)
	// agents holds the children each session dispatched, for its list_agents,
	// read_agent and stop_agent tools (IMM-3097, sessionagents.go).
	agents agentRegistry
	// mcp answers the harness's MCP requests (IMM-2675, mcpproxy.go); the
	// API sets it before Start. Nil: every request is refused.
	mcp *mcpProxy
	// skills reads a skill's bundle for a session's SkillFetch (IMM-2878,
	// SessionAPI.WithSkills); nil serves none.
	skills SkillSource
	// builtins are the built-in MCP servers (IMM-2754, IMM-3000), keyed by
	// name; nil when none is wired.
	builtins       *builtinMCPRegistry
	dispatchLimits dispatchLimits
	reserved       dispatchReservations

	mu       sync.Mutex
	swept    bool
	base     context.Context
	launcher LabLauncher
	active   map[string]*sessionRun
	// resuming holds the sessions a resume is launching here, until
	// it has registered the run in active or given up; a message arriving
	// meanwhile waits on the channel and then queues (IMM-2017).
	resuming map[string]chan struct{}
	wg       sync.WaitGroup
	// autoResume relaunches session id to send its queued messages
	// (IMM-2209); the API sets it (SessionAPI.resumeQueued). Nil: a
	// session with queued messages waits for the next message instead.
	autoResume func(id string) resumeOutcome
	// resumeBackoff is the wait before the first retry of an automatic
	// resume refused for now; each retry doubles it, up to
	// resumeBackoffMax (IMM-2209).
	resumeBackoff, resumeBackoffMax time.Duration
	// quotaBackoff is the wait before the first retry of a launch the
	// cluster's quota refused (IMM-2438); each retry doubles it, up to
	// quotaBackoffMax.
	quotaBackoff, quotaBackoffMax time.Duration
	// childQuotaWait bounds that wait for a dispatched child (IMM-2657); a
	// session's has no bound.
	childQuotaWait time.Duration
	// quotaNoticeEvery is how often a run that keeps waiting for quota says
	// so again; launchBound bounds one call to the launcher.
	quotaNoticeEvery, launchBound time.Duration
	// quota is the namespace's quota gate (sessionlaunch.go).
	quota quotaGate
	// helloTimeout is how long every launch's harness has to say Hello
	// before it is stopped (IMM-2201; resumes only before that). A resume
	// then counts as a launch that never said Hello (retried after a
	// backoff, up to maxNoHelloResumes); a first launch fails the
	// session (SessionEndNoHello).
	helloTimeout time.Duration
	// resumeSlots bounds the automatic resumes launching at once, so a
	// server start does not launch every session's harness together.
	// A slot is held from the resume until its harness says Hello or its
	// run ends.
	resumeSlots chan struct{}
	// noHello counts, per session, the launches in a row whose harness
	// ended without saying Hello while messages stayed queued. Each is
	// retried after a backoff, up to maxNoHelloResumes.
	noHello map[string]int
	// broker wakes the event streams of a session when its events are
	// stored or its run ends (IMM-2407, sessionstream.go).
	broker *eventBroker
	// listing wakes the listing streams when a list's rows change (IMM-2649,
	// listingbroker.go).
	listing *listingBroker
}

// resumeOutcome is what one automatic resume came to (IMM-2209).
type resumeOutcome int

const (
	// resumeSettled: resumed, or nothing to retry: another resume has it,
	// the session is gone or ended, or a refusal that will not change
	// gave its queued messages up as not sent.
	resumeSettled resumeOutcome = iota
	// resumeRetry: refused for now (the server cannot launch yet, a harness
	// of the session still runs, a store error): try again after a
	// backoff, for as long as the server runs.
	resumeRetry
)

// The automatic resume's bounds (IMM-2209).
const (
	defaultResumeBackoff    = time.Second
	defaultResumeBackoffMax = time.Minute
	// maxConcurrentResumes is how many automatic resumes launch at once.
	maxConcurrentResumes = 4
	// maxNoHelloResumes caps the retries of a session whose harness
	// keeps ending before it says Hello (a broken image, say), so it does
	// not launch a pod a minute for good. Its messages stay queued: the
	// next message or server start tries again.
	maxNoHelloResumes = 10
	// helloMargin is how much longer than the runtime's start
	// deadline a session's harness has to say Hello: Launch
	// returns once the pod is created, the pod then has the start deadline
	// to reach Running, and the margin covers the harness starting, dialling
	// the hub and saying Hello (which the hub allows 10 s once connected).
	helloMargin = time.Minute
)

// defaultHelloTimeout bounds how long a session's harness has to say
// Hello, for the default start deadline; WithStartDeadline sets it for the
// configured one. A pod that runs but never says Hello would otherwise run
// for good, since nothing else is armed before Hello (no idle timer, and the
// live view cannot read lost before any contact), and a resumed one would
// also hold its resume slot, so maxConcurrentResumes of those would stall
// every automatic resume.
var defaultHelloTimeout = helloTimeoutFor(settings.DefaultKubeStartDeadline)

// helloTimeoutFor is the Hello wait for a runtime start
// deadline: the deadline plus helloMargin, so a pod is never stopped
// for a missing Hello while it is still allowed to be starting.
func helloTimeoutFor(startDeadline time.Duration) time.Duration {
	return startDeadline + helloMargin
}

// The liveness bounds of a session's harness (IMM-2201).
const (
	// defaultSessionLostTimeout is how long a harness may read lost
	// before it is stopped. The hub reads it lost after 10 s without a
	// message (state.DefaultLivenessTimeout) and the Claude harness beats
	// every 3 s, so two minutes is many missed beats: long enough to ride
	// out a slow network or a node under load, short enough that a dead
	// harness whose stream never closed does not hold its turn for long.
	defaultSessionLostTimeout = 2 * time.Minute
	// defaultSessionLostCheck is how often the live view is read for
	// it.
	defaultSessionLostCheck = 5 * time.Second
)

// runCapOf is a provider's run_cap_seconds as a duration, zero for none
// (IMM-2201).
func (c *sessionRunner) runCapOf(seconds *int32) time.Duration {
	if seconds == nil || *seconds <= 0 {
		return 0
	}
	return time.Duration(*seconds) * c.runCapUnit
}

// newSessionRunner returns a runner over store. No session can
// start until Start.
func newSessionRunner(store sessionStore, log *zap.Logger) *sessionRunner {
	if log == nil {
		log = zap.NewNop()
	}
	return &sessionRunner{
		store: store, log: log,
		now: time.Now, lostTimeout: defaultSessionLostTimeout, lostCheck: defaultSessionLostCheck, runCapUnit: time.Second,
		compactDeadline: defaultCompactDeadline, compactTimer: realTimer,
		stopTimeout: defaultLabStopTimeout, flushEvery: defaultLabFlushEvery,
		heldTimeout:   settings.DefaultPermissionTimeout,
		slots:         newProviderSlots(),
		active:        map[string]*sessionRun{},
		resuming:      map[string]chan struct{}{},
		resumeBackoff: defaultResumeBackoff, resumeBackoffMax: defaultResumeBackoffMax,
		quotaBackoff: defaultQuotaBackoff, quotaBackoffMax: defaultQuotaBackoffMax, childQuotaWait: defaultChildQuotaWait, quotaNoticeEvery: defaultQuotaNoticeEvery, launchBound: defaultLaunchBound,
		helloTimeout: defaultHelloTimeout,
		resumeSlots:  make(chan struct{}, maxConcurrentResumes),
		noHello:      map[string]int{},
		broker:       newEventBroker(),
		listing:      newListingBroker(),
	}
}

// beginResume marks session id as being resumed here. It reports
// false when a resume of it already is; otherwise done ends the mark, after
// the resumed run is in active (or the resume gave up).
func (c *sessionRunner) beginResume(id string) (done func(), ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, busy := c.resuming[id]; busy {
		return nil, false
	}
	ch := make(chan struct{})
	c.resuming[id] = ch
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.resuming, id)
		close(ch)
	}, true
}

// resumingC is closed once the resume of id in progress here ends; nil
// when there is none.
func (c *sessionRunner) resumingC(id string) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.resuming[id]
}

// Sweep marks every session a previous server left running as
// interrupted, at the next generation, so that server's runs can no longer
// write to them (IMM-2129). serve calls it before the hub's Cleanup deletes
// the previous server's harness pods: a run whose harness Cleanup kills
// mid-turn would otherwise write failed, a final status, before the sweep
// could fence it, where interrupted (resumable) is the truth. Start sweeps
// too unless Sweep already has.
func (c *sessionRunner) Sweep(ctx context.Context) error {
	n, err := c.store.MarkRunningSessionsInterrupted(ctx)
	if err != nil {
		return fmt.Errorf("conversations: mark running conversations interrupted: %w", err)
	}
	if n > 0 {
		// The listener is already up when this runs (runBackground does not wait for it), so a stream may be open.
		c.listing.notifyAll()
		c.log.Info("sessions: sessions left running by a previous server marked interrupted",
			zap.String("scope", logging.ScopeAPI), zap.Int64("sessions", n))
	}
	// Attachments no queued message needs (IMM-2220), of every session: a
	// run deletes its own as it goes, so these are what a run that ended
	// without getting that far, or a refused send, left. A failure is not
	// fatal: the next run of each session deletes its own.
	switch n, err := c.store.DeleteSpentSessionAttachments(ctx, pgtype.UUID{}); {
	case err != nil:
		c.log.Warn("sessions: delete spent attachments failed", zap.String("scope", logging.ScopeAPI), zap.Error(err))
	case n > 0:
		c.log.Info("sessions: spent attachments deleted", zap.String("scope", logging.ScopeAPI), zap.Int64("attachments", n))
	}
	c.mu.Lock()
	c.swept = true
	c.mu.Unlock()
	return nil
}

// Start lets sessions start, launched through launcher and tied to
// ctx: when ctx ends every session stops its harness. First, unless
// Sweep has run, it sweeps. Call it once, before serving; call Wait after
// ctx ends.
func (c *sessionRunner) Start(ctx context.Context, launcher LabLauncher) error {
	c.mu.Lock()
	swept := c.swept
	c.mu.Unlock()
	if !swept {
		if err := c.Sweep(ctx); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.base, c.launcher = ctx, launcher
	resume := c.autoResume
	c.mu.Unlock()
	if resume != nil {
		// Messages a previous server left queued (a restart mid-queue, or a
		// deadline before they went) are sent now.
		ids, err := c.store.ListSessionsWithQueuedMessages(ctx)
		if err != nil {
			c.log.Warn("sessions: list sessions with queued messages failed", zap.Error(err))
		}
		for _, id := range ids {
			c.resumeLater(uuidString(id), nil, 0)
		}
	}
	return nil
}

// resumeLater resumes session id in the background to send its queued
// messages (IMM-2209), once after closes: the run that left them has ended
// here (nil: none has). attempt above 0 waits that attempt's backoff first.
// A resume refused for now (resumeRetry) is tried again after a backoff
// that doubles up to resumeBackoffMax, for as long as the server runs, so a
// queued message never expires. At most maxConcurrentResumes run at once,
// each until its harness says Hello or its run ends. Nothing is resumed
// once the server is shutting down; the next start sends them.
func (c *sessionRunner) resumeLater(id string, after <-chan struct{}, attempt int) {
	c.mu.Lock()
	resume, base := c.autoResume, c.base
	c.mu.Unlock()
	if resume == nil || base == nil || base.Err() != nil {
		return
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		if after != nil {
			select {
			case <-after:
			case <-base.Done():
				return
			}
		}
		for {
			if attempt > 0 {
				t := time.NewTimer(c.backoff(attempt))
				select {
				case <-t.C:
				case <-base.Done():
					t.Stop()
					return
				}
			}
			select {
			case c.resumeSlots <- struct{}{}:
			case <-base.Done():
				return
			}
			out := resumeSettled
			if base.Err() == nil {
				out = resume(id)
				if r := c.activeSession(id); r != nil && out == resumeSettled {
					select {
					case <-r.helloC:
					case <-r.lineC:
					case <-r.finished:
					case <-base.Done():
					}
				}
			}
			<-c.resumeSlots
			if out != resumeRetry || base.Err() != nil {
				return
			}
			attempt++
		}
	}()
}

// backoff is the wait before retry attempt (1 the first) of an automatic
// resume: resumeBackoff doubled per attempt, at most resumeBackoffMax.
func (c *sessionRunner) backoff(attempt int) time.Duration {
	d := c.resumeBackoff
	for i := 1; i < attempt && d < c.resumeBackoffMax; i++ {
		d *= 2
	}
	return min(d, c.resumeBackoffMax)
}

// forgetNoHello drops id's count of launches in a row without Hello: a
// launch said Hello, or the session ended with nothing to resume.
func (c *sessionRunner) forgetNoHello(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.noHello, id)
}

// noteNoHello counts a launch of id whose harness ended before Hello with
// messages queued, and returns how many in a row have (forgetNoHello
// resets it).
func (c *sessionRunner) noteNoHello(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noHello[id]++
	return c.noHello[id]
}

// Wait blocks until every session goroutine has written its final
// status.
func (c *sessionRunner) Wait() { c.wg.Wait() }

// harnessCounter is implemented by a launcher that can list the harnesses
// it has launched for a session, including ones this server no longer
// tracks (hubLauncher, through the Kubernetes driver).
type harnessCounter interface {
	LiveHarnesses(ctx context.Context, sessionID string) ([]string, error)
}

// liveHarnesses names the harnesses launched for session id that have
// not terminated, wherever they were launched from (IMM-2129). A launcher
// that cannot list them names none.
func (c *sessionRunner) liveHarnesses(ctx context.Context, id string) ([]string, error) {
	c.mu.Lock()
	launcher := c.launcher
	c.mu.Unlock()
	hc, ok := launcher.(harnessCounter)
	if !ok {
		return nil, nil
	}
	return hc.LiveHarnesses(ctx, id)
}

// harnessSessionLister is implemented by a launcher that can list every
// session's live harnesses in one call (hubLauncher).
type harnessSessionLister interface {
	LiveHarnessSessions(ctx context.Context) (map[string][]string, bool, error)
}

// liveHarnessSessions maps each session with a live harness, wherever
// it was launched from, to those harnesses, in one listing (IMM-2449). ok
// is false when the launcher cannot list them all at once; the caller then
// asks liveHarnesses per session. The map is never nil when ok.
func (c *sessionRunner) liveHarnessSessions(ctx context.Context) (live map[string][]string, ok bool, err error) {
	c.mu.Lock()
	launcher := c.launcher
	c.mu.Unlock()
	l, isLister := launcher.(harnessSessionLister)
	if !isLister {
		return nil, false, nil
	}
	live, ok, err = l.LiveHarnessSessions(ctx)
	if err != nil || !ok {
		return nil, ok, err
	}
	if live == nil {
		live = map[string][]string{}
	}
	return live, true, nil
}

// errSessionsUnavailable: Start has not run, or the server is
// shutting down.
var errSessionsUnavailable = errors.New("conversations cannot launch harnesses on this server")

// activeSession is the session with id in flight here, or nil.
func (c *sessionRunner) activeSession(id string) *sessionRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active[id]
}

// SessionIDEnv names the session's SDK session for the harness. It is
// the session id, so every container launched for the session
// shares one session (IMM-2010).
const SessionIDEnv = "HUDDLE_SESSION_ID"

// WorktreeIDEnv is set on a dispatched child's harness, to the child's
// session id (IMM-2656). The harness makes its own git worktree under
// that id when the workspace is a repository, and shares the parent's
// directory when it is not. A root session has none.
const WorktreeIDEnv = "HUDDLE_WORKTREE_ID"

// sessionResumable reports whether a session that ended with
// status can be resumed: idle (it ended between turns, so nothing was lost)
// and interrupted (the server went away mid-turn; the SDK's transcript holds
// what the turn got to). A stopped session stays stopped, because the
// user ended it, and a failed one stays failed: its harness or a turn broke.
// A person can reopen a stopped one with POST .../resume (IMM-2552), which
// makes it idle; a message alone never does.
func sessionResumable(status string) bool {
	return status == SessionIdle || status == SessionInterrupted
}

// errParentEnded: a child was launched under a session that is not in
// flight here, or that has already stopped its children (IMM-2652).
var errParentEnded = errors.New("the conversation that started this one has ended")

// errProjectDeleting: the project is being deleted, so nothing launches in
// it (IMM-2446).
var errProjectDeleting = errors.New("the project is being deleted, so no conversation can start in it")

// errSessionInFlight: a resume found the session already in flight
// on this server.
var errSessionInFlight = errors.New("the conversation is already in flight")

// sessionResume is what a resumed session continues from.
type sessionResume struct {
	// from is the status the session had before the resume claimed it,
	// idle or interrupted. A resume whose harness never says Hello goes back
	// to it, since the agent saw nothing.
	from string
	// messages are the stored messages, in order; new ones are numbered
	// after them.
	messages []sqlc.SessionMessage
	// lastSeq is the highest stored event seq; new events follow it.
	lastSeq int64
	// keep: the recorded end reason that kept the session's permission
	// mode for this launch (rollout, IMM-2635, or restart, IMM-2641); empty
	// when the mode was reset.
	keep string
	// by is who sent the resuming message: a user's OIDC subject or
	// token:<name> (IMM-2149), stored as the message's created_by.
	by string
	// key is the resuming message's idempotency key (IMM-2218).
	key keyedSend
	// attachments are the bytes of the queued messages' attachments
	// (IMM-2220), by session_attachments id.
	attachments map[string][]byte
}

// sessionRun is one session in flight on this server. Its
// goroutine (run) owns the session; prompts and the stop request reach it
// over channels.
type sessionRun struct {
	// facts are the facts session.md says, as launched and then updated by
	// refreshSessionContext (IMM-2776); factsDoc is the text the harness was
	// last given. Both under factsMu.
	facts    agentdocs.SessionFacts
	factsDoc string
	factsMu  sync.Mutex
	// integ is the launch's integration inputs (IMM-3054), kept so a live MCP
	// change re-renders the integration lines.
	integ integrationInputs
	// cloneRoots are the folders of the session's linked repositories
	// (/repos/<folder>), decided by the server at launch and never taken from
	// the harness (IMM-3055). Fixed for the run; a resume recomputes them.
	cloneRoots []string
	// cloneList are the repositories the launch asked the harness to clone
	// (IMM-3052), for the notice when its Hello does not say it clones.
	cloneList []RepoClone
	// mountList are the project volumes the run's pod mounts (IMM-3182),
	// stored as volume_mount events at the run's first Hello.
	mountList []integrations.Mount
	// heldRules are the project rules the harness last took (IMM-2580), under rulesMu.
	heldRules []storedRule
	rulesMu   sync.Mutex
	c         *sessionRunner
	id        pgtype.UUID
	idStr     string
	// gen is the generation the run was launched under; every write it
	// makes is fenced on it (IMM-2129).
	gen       int64
	projectID string
	// depth is how many sessions are above this one (IMM-2652): 0 for a
	// root. A session at the depth cap cannot dispatch (IMM-2653).
	depth int16
	// dispatching holds the request ids of the harness's dispatch requests
	// being served (IMM-2653), under mu.
	dispatching map[string]*dispatchCall
	// sentDispatches are the newest blocking results sent (IMM-3096), under mu,
	// oldest first in sentOrder: a detach that crosses a result finds it here.
	sentDispatches map[string]*sentDispatch
	sentOrder      []string
	// mcpAllowed is the set of MCP server names this run may use. It starts
	// as the launch config's (MCPServersEnv, IMM-2675) and is replaced as a
	// whole by refreshRunMCP when a server changes (IMM-2774): read it
	// through mcpAllows and mcpAllowedNames, never directly, because both
	// take mu. mcpLaunch is who the
	// launch was for, so a recompute applies the launch's own rules.
	// mcpCalls holds the request ids of the harness's MCP requests being
	// served, under mu.
	mcpAllowed map[string]bool
	// skillSet is the ids of the skills this run launched with (SkillsEnv,
	// IMM-2878), fixed at launch and read without a lock; skills is the same
	// list in launch order, which a dispatched child inherits. skillsBusy
	// counts the bundle reads in flight.
	skillSet   map[string]bool
	skills     []skills.Launched
	skillsBusy atomic.Int32
	mcpLaunch  mcpLaunch
	mcpCalls   map[string]*mcpCall
	// mcpNoticed holds the MCP notices this run has raised, by server and
	// slot ("<server>/auth" or "<server>/unreachable", see
	// noticeMCPFailure), under mu: each is raised once per run (IMM-2678).
	mcpNoticed map[string]bool
	// worktree is what the harness said about this child's kept git
	// worktree at its end (IMM-2656), under mu; nil when it said nothing
	// (removed, shared, or the harness died first).
	worktree *harnessv1.WorktreeReport
	// repoClones counts the repository clone reports this run stored
	// (IMM-3041), under r.mu.
	repoClones int
	// worktreeReported is set once the harness sent any worktree report;
	// worktreeOrphan once its stream ended with none from a child that owed
	// one. Both under mu.
	worktreeReported, worktreeOrphan bool
	// parentID is the session that started this one (IMM-2652), empty
	// for a root. A run's children are the runs in c.active that name it.
	parentID string
	// childrenClosed is set, under the runner's mu, once the run has stopped
	// its children for the last time: no child may launch after it.
	childrenClosed bool
	// childrenStopping is set, under mu, once the run stops its children
	// (a stop, or the run ending), so a child's end is then no news for it
	// (IMM-3096).
	childrenStopping bool
	// firstBy is who sent the launch's first message: the session's
	// creator, or a resume's sender.
	firstBy string
	// starter is the person the run's built-in MCP calls are attributed to
	// (mail reply-to, an integration's requester). It is firstBy, except that a
	// resume caused by a finished sub-agent's result (IMM-3096) is no
	// person's: the session's own author keeps it.
	starter string
	// mcpOwner is the owner of the personal MCP servers this run was
	// launched with (labPlan.mcpOwner); empty when it has none. Unlike firstBy
	// it does not depend on who sent the launching message.
	mcpOwner string
	// subscription is the Claude subscription this run's harness uses, and
	// subscriptionOwner its owner (labPlan.subscription, IMM-2958); both empty
	// for a provider launch. subNoticed (under mu) holds the notices this run
	// has raised, one of each.
	subscription, subscriptionOwner string
	subNoticed                      map[string]bool
	// mcpRequester is a child's requester (IMM-2782): the parent's turn
	// that dispatched it, fixed when it launched. A root's is the zero value
	// and its requester is read from its turn (requesterNow), under mu.
	mcpRequester mcpRequester
	// provider is the session's provider, whose slots its turns take
	// (IMM-2017), and launchLimit its concurrency limit at launch.
	provider    pgtype.UUID
	launchLimit *int32
	// model is the model the run was launched with, for the capability
	// error hook (IMM-2718, noteCapabilityError).
	model string
	// runCap is the provider's run cap at launch (IMM-2201): the longest one
	// turn may run before the session is stopped. Zero: no cap.
	runCap time.Duration
	// providerInline is whether the session's model takes inline
	// attachment blocks (ProviderAPI.InlineSupport, IMM-2718).
	providerInline inlineSupport
	spec           runtime.Spec
	// networkStale is set when a change to the project's network rules did
	// not reach this run (IMM-2771), guarded by mu: its Restart hint stays up.
	networkStale bool
	scrub        labScrubber
	log          *zap.Logger
	// senders caches a subject's label for the prefix (IMM-2023); only the
	// drive goroutine's dispatch reads or writes it.
	senders map[string]string
	// resumedFrom is the status a resumed session had before this
	// launch, empty for a new one.
	resumedFrom string
	// keepReason: the end reason (rollout, IMM-2635, or restart, IMM-2641) of
	// the session this launch resumed and kept the permission mode of;
	// empty for a launch that reset it.
	keepReason string
	// priorMessages are the messages stored before a resume, numbered
	// before prompts; prior is the summary stored before it, which this
	// launch's counts are added to, and seqBase the last event seq stored
	// before it.
	priorMessages []ConversationMessage
	// priorKeys are the keyed messages stored before a resume, by key
	// (IMM-2218): a repeat of one is answered with it.
	priorKeys map[string]priorKey
	prior     *LabRunSummary
	seqBase   int64
	// nBase is the highest stored message n before a resume: new messages
	// are numbered after it, so a gap left by a dropped insert never
	// reuses an n or a prompt id.
	nBase int

	ctx      context.Context
	cancel   context.CancelFunc
	finished chan struct{}
	// slotWait is the provider slot this run last asked for, so a "process
	// next" from another goroutine can move it up its provider's line
	// (IMM-2025). It may be granted or given back by then; promote then
	// does nothing.
	slotWait atomic.Pointer[providerSlot]

	// waitingSlot is set while the run's next turn waits in its provider's
	// slot line and the stored status says queued (IMM-2413). It is
	// guarded by mu, like every status write the run queues.
	waitingSlot bool
	// helloC is closed at the harness's first Hello (helloed).
	helloC chan struct{}
	// lineC is closed once the run has to wait in its provider's line for
	// the slot it launches on (IMM-2438), a run that is granted at once
	// never closing it. A resume holds one of the automatic resumes' slots
	// until its harness says Hello, so the ones waiting for a pod do not
	// hold it up: it releases when the run is in line.
	lineC    chan struct{}
	lineOnce sync.Once
	// launchWaiting is true while the run has no harness yet and waits for
	// its slot or for the quota (r.mu): a redirect may still move it, which
	// it may not once the harness is starting.
	launchWaiting bool
	// autoKick wakes watchAutoMode (IMM-2581): a prompt or a snapshot just
	// arrived, or the mode just changed.
	autoKick chan struct{}
	// promptReq carries follow-up messages to the run goroutine, which is
	// the only one that prompts the session.
	promptReq chan labPromptReq
	// slotOps carries a dispatch's slot yield and re-acquire to the run
	// goroutine, which owns the run's provider slot (IMM-2654).
	slotOps chan slotOp
	// stopReq closes (once, under mu) when the user asks to stop.
	stopReq chan struct{}
	// redirectReq closes (once, under mu) to end the run between turns so a
	// resume relaunches it on a new provider or model (IMM-2027).
	redirectReq chan struct{}
	// redirecting: closing is for a redirect (holdRedirect), which a user's
	// stop still overrides (IMM-2027).
	redirecting bool
	// supersededC closes (once, under mu) when a fenced write found that a
	// newer launch owns the session; the run then stops its harness.
	supersededC chan struct{}

	mu      sync.Mutex
	session LabSession
	counter labCounter
	pending []sessionEvent
	// ops are the message and status writes, stored in order.
	ops      []sessionOp
	seq      int64
	dropped  int
	droppedO int
	started  time.Time
	// prompts are the messages of this launch, in order: those a resume
	// found still queued (IMM-2209), then each the server accepts. Each is
	// sent to the harness once its provider has a free slot (IMM-2017), as
	// soon as it arrives while one is held, mid-turn included, so the agent
	// may fold it into the turn running (IMM-2209). It stays queued until
	// the agent takes it in (PromptConsumed).
	prompts []labPrompt
	// inFlight is set from the start until the latest message's turn
	// completes, and again from each later message until its turn does:
	// while a turn is open or a message is queued.
	inFlight bool
	// harnessTurn is the id of a turn the harness started on its own while
	// nothing was in flight (a background agent finished and the main
	// agent picks up its result, IMM-2639), until that turn completes. The
	// session reads running for as long as it is open.
	harnessTurn string
	// closing is set once the session has decided to end; no message
	// or stop is accepted after it.
	closing     bool
	userStopped bool
	// stopping is set from the moment a stop of an in-flight run is
	// accepted (a person's stop, the run cap, a lost or superseded harness,
	// a server-side end) until the run is gone (IMM-2263), and stoppingSince
	// is when. A shutdown between turns never sets it: nothing is running.
	stopping      bool
	stoppingSince time.Time
	// helloed is set once the harness said Hello: a launch that never got
	// that far is not resumed on its own to send what is queued.
	helloed bool
	// superseded is set once a fenced write was refused (supersededC).
	superseded bool
	// fatal says one of the runner's own errors (the deadline, a failed
	// prompt, a cut-off stream) ended the session. A cancel is not one:
	// it is a stop (requestStop), IMM-2156.
	fatal bool
	// endReason is what ended the session (LabEnd*), the first one seen.
	endReason string
	// structuredCapable is whether the harness's Hello advertised
	// structured_output (IMM-2191), and temperatureCapable whether it
	// advertised temperature (IMM-2219).
	structuredCapable  bool
	temperatureCapable bool
	// unattended is the session's unattended setting (IMM-2217,
	// sessionunattended.go), and toolAttempted the prompt ids whose
	// turns attempted a tool. turnViolated holds, by turn id, why a turn
	// broke the rule (a tool attempt or an ask), so every message folded
	// into that turn (IMM-2209) fails with it too, not only the one whose
	// turn was open. unattendedViolated is set once a turn has failed for
	// an ask or a tool attempt, so a single-reply session ends failed
	// rather than stopped (singleReplyEndLocked).
	unattended         bool
	toolAttempted      map[string]bool
	turnViolated       map[string]string
	unattendedViolated bool
	// consumedCapable is whether it advertised prompt_consumed (IMM-2209):
	// a message is then taken in at its PromptConsumed, else at its
	// TurnStarted.
	consumedCapable bool
	// delivery is how its harness delivers attachments, from its Hello
	// (IMM-2220): a message with one it can deliver neither inline nor as a
	// file is never sent. Zero before Hello.
	delivery attachmentDelivery
	// freshCapable is whether it advertised fresh_turns (IMM-2221): a fresh
	// message is sent only to a harness that did.
	freshCapable bool
	// interruptCapable is whether it advertised interrupt_turn (IMM-2026,
	// sessioninterrupt.go).
	interruptCapable bool
	// dispatchBackgroundDefault is whether the live Hello advertised
	// dispatch_background_default (IMM-3103): only then is an unset
	// DispatchRequested.background the server's to decide. Taken from every
	// Hello, so a reconnect restates it.
	dispatchBackgroundDefault atomic.Bool
	// interrupting is the turn a "send now" has asked the harness to
	// interrupt (IMM-2026), until a completion of that turn arrives
	// (however it ended). It has no timeout of its own: the turn's end
	// clears it, and a run that ends (harness death, a stop, the run cap, a
	// lost harness) takes it along. All it does is stop this run sending
	// further messages and refuse process next, so a turn that never ends
	// is the run cap's and the liveness checks' to bound, as without it.
	// slotHandoff: the cut turn is over, so the provider slot it held stays
	// with this run and whatever is unsent goes now, not after a new place
	// in the provider's line.
	interrupting string
	slotHandoff  bool
	// cancelled is the latest turn a person cancelled (cancel turn,
	// IMM-2452, sessioncancelturn.go): its completions are stored as
	// cancelled, with who and when. interrupting is set with it while the
	// cut is pending.
	cancelled turnCancel
	// compactCapable is whether the harness advertised compact_context
	// (IMM-2455, sessioncompact.go), compacting the compaction a person
	// asked for until its FINISHED arrives (nothing more goes to the harness
	// meanwhile), and contextFill the latest ContextUsage of this launch.
	compactCapable bool
	compacting     compactRequest
	contextFill    *ConversationContext
	// compactExpired carries the id of a compaction whose deadline passed
	// to the drive loop (sessioncompact.go).
	compactExpired chan string
	// cancelKick tells the drive loop that a queued message was cancelled
	// (cancelQueued, IMM-2786), so it gives back the slot nothing needs and
	// settles the session idle when nothing is left. Buffered: the loop may
	// not be running yet (the harness is launching).
	cancelKick chan struct{}
	// replies follows each turn's reply text (IMM-2212).
	replies  turnReplies
	flushNow chan struct{}

	// singleReply stops the session once its first message's turn
	// completes (IMM-2222). Such a session takes no follow-up, so it
	// is never resumed and this launch is its only one; it therefore never
	// ends idle or interrupted, only stopped or failed
	// (singleReplyEndLocked).
	singleReply bool
}

// turnReplies follows the reply text of a run's turns (IMM-2212): the text
// of the root agent's last Message in each turn. A Message carries no turn
// id, so it goes to the turn most recently started and not yet completed.
// That is the one turn open, except while a prompt that never ran is
// failed under a turn of its own inside an open unprompted turn (harness
// README, Failing a prompt that never ran), which completes at once with
// no text. The newest open turn rather than the oldest, so a turn whose
// TurnCompleted was lost does not take the text of every turn after it. A
// Message while no turn is open is no turn's reply.
type turnReplies struct {
	// open are the turns started and not completed, oldest first, and
	// text the reply so far of each.
	open []string
	text map[string]string
	// last is the most recently completed turn and its reply, for a prompt
	// folded into a running turn, which completes under that turn's id
	// after it (harness README, Folds).
	lastID, lastText string
}

// started notes a turn starting.
func (t *turnReplies) started(turnID string) {
	if turnID == "" {
		return
	}
	if t.text == nil {
		t.text = map[string]string{}
	}
	if _, ok := t.text[turnID]; ok {
		return
	}
	t.open = append(t.open, turnID)
	t.text[turnID] = ""
}

// message notes a root agent's Message text.
func (t *turnReplies) message(text string) {
	if len(t.open) == 0 {
		return
	}
	t.text[t.open[len(t.open)-1]] = text
}

// completed ends a turn and answers its reply: the last root text, or for
// a turn completed again (a folded prompt) the text it ended with.
func (t *turnReplies) completed(turnID string) string {
	if text, ok := t.text[turnID]; ok {
		delete(t.text, turnID)
		for i, id := range t.open {
			if id == turnID {
				t.open = append(t.open[:i], t.open[i+1:]...)
				break
			}
		}
		t.lastID, t.lastText = turnID, text
		return text
	}
	if turnID != "" && turnID == t.lastID {
		return t.lastText
	}
	return ""
}

// replyText is text as a message's stored reply: with no NUL (which
// Postgres cannot store) or invalid UTF-8, then scrubbed, and at most
// maxTurnReply bytes. It sanitises before it scrubs, as settleTurn does
// for a turn's error: dropping a NUL after scrubbing would join the two
// halves of a credential the NUL had split, past the scrubber.
func (r *sessionRun) replyText(text string) string {
	text = strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), "")
	return truncateRunes(r.scrub.text(text), maxTurnReply)
}

// sessionEvent is one event queued for storage.
type sessionEvent struct {
	seq        int64
	receivedAt time.Time
	kind       string
	event      []byte
}

// sessionOp is one queued message or status write.
type sessionOp struct {
	insert *sqlc.InsertSessionMessageParams
	// start records a message's turn id once its turn starts, so a stored
	// message shows whether it reached the harness (IMM-2017).
	start    *sqlc.StartSessionMessageParams
	complete *sqlc.CompleteSessionMessageParams
	// consume records when the agent took a message in (IMM-2209).
	consume *sqlc.ConsumeSessionMessageParams
	// priority records that a queued message was moved up (IMM-2025).
	priority *sqlc.SetSessionMessagePriorityParams
	status   *sqlc.SetSessionStatusParams
}

// freshUnsupportedReason is why a session stops when a fresh message
// (IMM-2221) is due to go to a harness whose Hello did not advertise
// fresh_turns: that harness would run the turn with the session's
// history, the one thing a fresh message asks it not to do.
const freshUnsupportedReason = "the message asks for a fresh turn, but the conversation's harness does not support fresh turns (its Hello did not advertise fresh_turns), so it was stopped before the message was sent"

// startSession registers the session and starts its goroutine.
// row is its sessions row, already created running by the caller;
// first is the first message, sent once the harness says Hello.
func (c *sessionRunner) startSession(row sqlc.Session, p labPlan, first string, schema *outputSchema, attachments ...promptAttachment) (*sessionRun, error) {
	r, _, err := c.launchSession(row, p, first, schema, nil, false, nil, attachments...)
	return r, err
}

// resumeSession relaunches an ended session (IMM-2010) with text
// as its next message, which it records at once and returns. row is the
// sessions row, already claimed running by the caller
// (ResumeSession); from says what it continues from.
func (c *sessionRunner) resumeSession(row sqlc.Session, p labPlan, text string, schema *outputSchema, from sessionResume, attachments ...promptAttachment) (*sessionRun, LabPrompt, error) {
	return c.resumeMessage(row, p, text, schema, nil, false, from, attachments...)
}

// resumeMessage is resumeSession with temp and fresh (IMM-2221).
func (c *sessionRunner) resumeMessage(row sqlc.Session, p labPlan, text string, schema *outputSchema, temp *float64, fresh bool, from sessionResume, attachments ...promptAttachment) (*sessionRun, LabPrompt, error) {
	return c.launchSession(row, p, text, schema, temp, fresh, &from, attachments...)
}

// launchSession is startSession, or resumeSession when
// resume is set. schema is the first message's output schema, nil for an
// unstructured one, temp its temperature (IMM-2219), nil for the
// provider's default, fresh whether it asks for a fresh turn (IMM-2221),
// and attachments its attachments (IMM-2220), already fetched and stored.
func (c *sessionRunner) launchSession(row sqlc.Session, p labPlan, first string, schema *outputSchema, temp *float64, fresh bool, resume *sessionResume, attachments ...promptAttachment) (*sessionRun, LabPrompt, error) {
	c.mu.Lock()
	base, launcher := c.base, c.launcher
	c.mu.Unlock()
	if launcher == nil || base == nil || base.Err() != nil {
		return nil, LabPrompt{}, errSessionsUnavailable
	}
	if !row.ProjectID.Valid {
		return nil, LabPrompt{}, errors.New("conversations: the conversation has no project")
	}
	id := uuidString(row.ID)
	project := uuidString(row.ProjectID)
	env := make(map[string]string, len(p.projectEnv)+len(p.env)+4)
	// The project's secrets first (IMM-2461), so every value the server
	// sets below wins on a name both use; the API refuses such names
	// anyway (validateSecretName).
	for k, v := range p.projectEnv {
		env[k] = v
	}
	for k, v := range p.env {
		env[k] = v
	}
	if p.subscription != "" {
		// No fallback to an API key, ever (IMM-2958): whatever a project
		// secret or the plan put in env that would take precedence over the
		// subscription's login is removed, after every source has been merged.
		stripSubscriptionEnv(env)
	}
	// The scoped GitHub token (IMM-3004), after the project's secrets so its
	// names win, and redacted and scrubbed like one.
	ghNames, ghValues := p.github.apply(env)
	// The project's volume mounts, for the harness's system prompt (IMM-3182).
	applyVolumeMounts(env, p.mounts)
	names, values := projectSecretsDelivered(p.projectEnv, env)
	names, values = append(names, ghNames...), append(values, ghValues...)
	if len(names) > 0 {
		// Names only, so the harness redacts these values whatever their
		// names look like (harnesses/claude, secretValues).
		env[ProjectSecretNamesEnv] = strings.Join(names, ",")
	}
	env[SessionIDEnv] = id
	if row.ParentSessionID.Valid {
		env[WorktreeIDEnv] = id
	}
	if p.instructions != "" {
		// IMM-2566: the agent instructions, appended to the system prompt.
		env[AgentInstructionsEnv] = p.instructions
	}
	if p.profile.set() {
		// IMM-2883: the launch profile of a dispatched child, as resolved at
		// its dispatch (IMM-2892).
		env[ProfileEnv] = p.profile.Name
		if p.profile.AllowedTools != nil {
			env[ProfileToolsEnv] = strings.Join(p.profile.AllowedTools, ",")
		}
		if p.profile.SystemPrompt != "" {
			env[ProfilePromptEnv] = p.profile.SystemPrompt
		}
	}
	if row.Unattended {
		// No tools and nobody asked (IMM-2217).
		env[UnattendedEnv] = "1"
	} else {
		// Hold gated tool calls for a person's decision (IMM-2011).
		env[AskPermissionEnv] = "1"
	}
	var launchMCP []string
	// A profile offers no MCP server (IMM-2883), so a coder child is told none.
	if !row.Unattended && !p.profile.set() {
		// The MCP servers this session may use (IMM-2675): names only.
		launchMCP = mcpNames(p.mcpServers)
		if len(launchMCP) > 0 {
			env[MCPServersEnv] = strings.Join(launchMCP, ",")
			if v := mcpToolsEnvValue(p.mcpTools, launchMCP); v != "" {
				// IMM-2870: which of those servers' tools the project selected.
				env[MCPToolsEnv] = v
			}
		}
	}
	// The skills this session may use (IMM-2878): ids, names and digests
	// only; the harness fetches each bundle from the hub.
	launchSkills := launchSkillsOf(row, p)
	if v := skills.EnvValue(launchSkills); v != "" {
		env[SkillsEnv] = v
	}
	// IMM-2766: the facts of this session for the agent's Read tool, from
	// the values just put in env, so the file cannot say more or less than
	// the pod has.
	launchFacts := sessionFacts(p, id, row.Unattended, launchMCP, names)
	if !row.Unattended {
		// The goal (IMM-3058): in the env for the harness and in session.md.
		gctx, gcancel := context.WithTimeout(base, labWriteTimeout)
		g := c.readGoal(gctx, row.ID)
		gcancel()
		if v := goalEnvValue(g); v != "" {
			// IMM-3075: this launch-time session.md always names goal_report,
			// because the harness's capabilities are unknown before its Hello.
			// A harness without session_goal ignores the goal anyway; the
			// next setSessionGoal re-render drops the sentence. Accepted as
			// cosmetic.
			env[SessionGoalEnv] = v
			launchFacts.Goal = goalFactOf(g)
		}
	}
	launchDoc := agentdocs.RenderSession(launchFacts)
	env[SessionContextEnv] = launchDoc
	harnessCLI := ""
	if c.harnessCLI != nil {
		// IMM-3087: the first injected launch records the harness it runs, and
		// a resume runs that one.
		hctx, hcancel := context.WithTimeout(base, labWriteTimeout)
		var herr error
		harnessCLI, herr = c.harnessCLI(hctx, row)
		hcancel()
		if herr != nil {
			return nil, LabPrompt{}, fmt.Errorf("conversations: %w", herr)
		}
	}
	ctx, cancel := context.WithCancel(base)
	r := &sessionRun{
		c: c, id: row.ID, idStr: id, gen: row.Generation, projectID: project, firstBy: row.CreatedBy, starter: row.CreatedBy,
		parentID: parentIDOf(row), depth: row.Depth,
		provider: p.provider.ID, model: p.cfg.Model, launchLimit: p.provider.ConcurrencyLimit, runCap: c.runCapOf(p.provider.RunCapSeconds),
		providerInline: c.launchInline(p),
		spec: runtime.Spec{
			HarnessKind: p.cfg.Harness,
			Command:     p.harness.Command,
			// The image stored on the session (IMM-2483).
			Image: sessionImage(row, p.harness.Image),
			// The harness CLI image injected into a catalog image (IMM-3087, IMM-3112).
			HarnessCLIImage: harnessCLI,
			Env:             env,
			// The project's own volumes, never scratch ones.
			ProjectID: project,
			Scratch:   false,
			// So the driver can list this session's harnesses
			// (liveHarnesses).
			SessionID: id,
			// The provider's own addresses (IMM-2260).
			ProviderEgress: p.egress,
			// The project's in-cluster Services (IMM-2464).
			ServiceEgress: p.serviceEgress,
			// The project's internet egress toggle (IMM-2486).
			InternetEgress: p.internetEgress,
			// The Claude subscription the session runs on (IMM-2958).
			SubscriptionID: p.subscription,
			// The image's pod resources (IMM-2619).
			Resources: p.resources,
			// The project's volumes (IMM-3030).
			Mounts: p.mounts,
			// The session's repository workspace (IMM-3041).
			RepoWorkspace: c.repoWorkspaceFor(p.github.workspace, row.ID),
		},
		// The provider's credential and every project secret the harness
		// holds, whatever its name (IMM-2461).
		scrub: newLabScrubber(append([][]byte{p.secret}, values...)...),
		log: c.log.With(zap.String("scope", logging.ScopeAPI), zap.String("session_id", id),
			zap.String("project_id", project)),
		ctx:            ctx,
		cancel:         cancel,
		finished:       make(chan struct{}),
		compactExpired: make(chan string),
		cancelKick:     make(chan struct{}, 1),
		helloC:         make(chan struct{}),
		lineC:          make(chan struct{}),
		autoKick:       make(chan struct{}, 1),
		promptReq:      make(chan labPromptReq),
		slotOps:        make(chan slotOp),
		stopReq:        make(chan struct{}),
		redirectReq:    make(chan struct{}),
		supersededC:    make(chan struct{}),
		counter:        newLabCounter(),
		started:        c.now(),
		inFlight:       true,
		flushNow:       make(chan struct{}, 1),
		singleReply:    row.SingleReply,
		unattended:     row.Unattended,
		mcpAllowed:     mcpSet(launchMCP),
		skills:         launchSkills,
		skillSet:       skillIDs(launchSkills),
		facts:          launchFacts,
		integ:          integrationInputsOf(p),
		cloneRoots:     cloneRootsOf(p.github.clones),
		cloneList:      p.github.clones,
		mountList:      p.mounts,
		factsDoc:       launchDoc,
		mcpOwner:       p.mcpOwner,
		subscription:   p.subscription, subscriptionOwner: p.subscriptionOwner,
		mcpLaunch:     p.mcpLaunch,
		mcpRequester:  p.mcpRequester,
		senders:       map[string]string{},
		toolAttempted: map[string]bool{},
		turnViolated:  map[string]string{},
	}
	if w := r.spec.RepoWorkspace; w != nil {
		w.Result = r.repoWorkspaceResult
	}
	if resume != nil {
		r.resumedFrom, r.seq, r.seqBase = resume.from, resume.lastSeq, resume.lastSeq
		r.firstBy, r.keepReason = resume.by, resume.keep
		if !strings.HasPrefix(resume.by, subagentSubjectPrefix) {
			r.starter = resume.by
		}
		r.priorMessages = make([]ConversationMessage, 0, len(resume.messages))
		for _, m := range resume.messages {
			r.nBase = max(r.nBase, int(m.N))
			if m.Queued {
				// Still queued when the last launch ended (IMM-2209): it is
				// this launch's to send, first, under its own n and id.
				schema, err := parseOutputSchema(m.OutputSchema)
				if err != nil {
					r.log.Warn("session: a queued message's stored output_schema no longer parses; it is sent unstructured", zap.Int32("n", m.N), zap.Error(err))
				}
				ims, ok := queuedAttachments(m, resume.attachments)
				if !ok {
					// Its attachments are no longer kept (a write that failed):
					// sending the text alone would answer another message.
					r.priorMessages = append(r.priorMessages, r.failQueuedWithoutAttachments(m))
					continue
				}
				r.prompts = append(r.prompts, labPrompt{n: int(m.N), id: m.PromptID, text: m.Prompt, sentAt: m.SentAt.Time,
					author: m.CreatedBy, queued: true, priority: m.Priority, schema: schema, temperature: rowTemperature(m.Temperature), fresh: m.Fresh, attachments: ims,
					key: m.IdempotencyKey.String, hash: m.RequestHash})
				continue
			}
			cm := sessionMessageFromRow(m)
			r.priorMessages = append(r.priorMessages, cm)
			if m.IdempotencyKey.Valid {
				if r.priorKeys == nil {
					r.priorKeys = map[string]priorKey{}
				}
				r.priorKeys[m.IdempotencyKey.String] = priorKey{hash: m.RequestHash, sentAt: m.SentAt.Time, message: cm}
			}
		}
		if row.Summary != nil {
			var s LabRunSummary
			if err := json.Unmarshal(row.Summary, &s); err == nil {
				r.prior = &s
			}
		}
	}
	c.mu.Lock()
	if c.projectDeletingLocked(project) {
		// Checked in the step that registers the run, so StopProject's mark
		// and its one pass cannot miss a launch: it either sees the run in
		// c.active or this check sees the mark.
		c.mu.Unlock()
		cancel()
		return nil, LabPrompt{}, errProjectDeleting
	}
	if _, ok := c.active[id]; ok {
		c.mu.Unlock()
		cancel()
		return nil, LabPrompt{}, errSessionInFlight
	}
	if parent := r.parentID; parent != "" && resume == nil {
		// A new child launches only under a parent that is still in flight and
		// has not yet stopped its children for the last time (IMM-2652): the
		// check and the registration are one step under c.mu, so a child
		// cannot slip in after its parent's final sweep (stopChildren).
		if p := c.active[parent]; p == nil || p.childrenClosed {
			c.mu.Unlock()
			cancel()
			return nil, LabPrompt{}, errParentEnded
		}
	}
	if r.parentID != "" && resume == nil {
		// The reservation the dispatch made for this child ends as it
		// registers, so it is counted once (IMM-2653).
		c.takeReservationLocked(r.parentID, row.ParentToolCallID.String)
	}
	c.active[id] = r
	c.mu.Unlock()
	// What the launch could not apply of the project's egress (IMM-2464),
	// first, so it reads before the message it affects.
	for _, n := range p.egressNotices {
		r.notice(n)
	}
	// And a GitHub token that could not be had (IMM-3004).
	for _, n := range p.githubNotices {
		r.notice(n)
	}
	// And the personal MCP servers it attached or withheld (IMM-2747), which
	// every person in the session reads. An unattended session has no MCP
	// servers, so it has no notice about them either.
	if !row.Unattended {
		for _, n := range p.mcpNotices {
			r.notice(n)
		}
	}
	// Recorded now, so a resume can answer with it and a message sent
	// before Hello queues behind it; sent once the harness says Hello. A
	// resume with no message of its own (IMM-2209, resumeQueued) only
	// sends the queued ones.
	var sent LabPrompt
	if first != "" {
		var k keyedSend
		if resume != nil {
			k = resume.key
		}
		sent = r.accept(first, r.firstBy, schema, temp, fresh, k, attachments...)
	} else {
		r.mu.Lock()
		r.ops = append(r.ops, r.statusOpLocked(SessionRunning))
		r.mu.Unlock()
	}
	c.wg.Add(1)
	go r.run(base, launcher)
	return r, sent, nil
}

// projectSecretsDelivered are the names, sorted, of the project secrets
// (projectEnv) that env still carries (a name the server set over is the
// server's value), and the values of all of them, sorted by name, for the
// scrubber: a secret is scrubbed whether or not it reached the harness.
func projectSecretsDelivered(projectEnv, env map[string]string) ([]string, [][]byte) {
	all := make([]string, 0, len(projectEnv))
	for k := range projectEnv {
		all = append(all, k)
	}
	sort.Strings(all)
	names := make([]string, 0, len(all))
	values := make([][]byte, 0, len(all))
	for _, k := range all {
		if env[k] == projectEnv[k] {
			names = append(names, k)
		}
		values = append(values, []byte(projectEnv[k]))
	}
	return names, values
}

// run drives the session to its end and writes its final status. It
// never uses a request's context.
func (r *sessionRun) run(base context.Context, launcher LabLauncher) {
	defer r.c.wg.Done()
	defer close(r.finished)
	defer func() {
		r.c.mu.Lock()
		delete(r.c.active, r.idStr)
		r.c.mu.Unlock()
		r.cancel()
		// A pod of this server is going away, so there may be room for the
		// launches waiting for quota (IMM-2438).
		r.mu.Lock()
		hadPod := r.session != nil
		r.mu.Unlock()
		if hadPod {
			go r.c.quota.open()
		}
		// The run is over and its final status stored: an open stream ends.
		r.c.broker.notify(r.idStr)
		r.c.listing.notify(r.projectID)
	}()

	writerDone := make(chan struct{})
	stopWriter := make(chan struct{})
	go r.writer(stopWriter, writerDone)

	status := r.drive(base, launcher)
	// Its children go with it (IMM-2652), however it ended: stopped, deleted,
	// finished idle, failed or lost. A child's own run stops its children
	// the same way, so a grandchild stops too.
	r.stopChildren()

	close(stopWriter)
	<-writerDone
	r.finish(status)
}

// drive launches the harness, drains its events, prompts it and stops it,
// returning the session's final status.
func (r *sessionRun) drive(base context.Context, launcher LabLauncher) string {
	// The harness's pod is launched only once the session's turn has
	// its provider's slot (IMM-2438), and a quota refusal waits and retries.
	sess, launchSlot, err := r.launchInLine(base, launcher)
	if err != nil {
		if end, ok := r.launchEnd(base, err); ok {
			return end
		}
		r.fail("launch: " + err.Error())
		if base.Err() == nil {
			r.launchFailed(err.Error())
		}
		switch {
		case r.singleReply:
			// Never interrupted (IMM-2222): it cannot be resumed.
			if base.Err() != nil {
				r.mu.Lock()
				r.endedLocked(SessionEndInterrupted)
				r.mu.Unlock()
			}
			return SessionFailed
		case base.Err() != nil:
			return SessionInterrupted
		case r.resumedFrom != "":
			// The agent saw nothing, so the session can be resumed again.
			return r.resumedFrom
		}
		return SessionFailed
	}
	r.mu.Lock()
	r.session = sess
	r.mu.Unlock()
	// A fact that changed while the harness was launching (IMM-2776).
	if err := r.refreshSessionContext(r.ctx, nil); err != nil {
		r.log.Warn("session context catch-up failed", zap.Error(err))
	}
	// The project's always-allow rules, before any prompt is sent (IMM-2417).
	r.c.loadProjectRules(r.ctx, r)
	if r.c.afterLaunch != nil {
		// Network rules that changed while the pod was being made (IMM-2771).
		r.c.afterLaunch(r.ctx, r)
	}
	// Unanswered held calls are denied after the timeout (IMM-2012), until
	// the run ends.
	go r.watchHeldCalls(r.ctx, sess)
	// Prompts an Auto-mode session allows (IMM-2581).
	go r.watchAutoMode(r.ctx)

	var stopOnce sync.Once
	// idle is true for a shutdown between turns only: nothing is running, so
	// it does not show Stopping (IMM-2263). It is passed in, not read from
	// endReason, so it does not depend on call order.
	stop := func(idle bool) {
		r.mu.Lock()
		r.closing = true
		if !idle {
			r.markStoppingLocked()
		}
		r.mu.Unlock()
		stopOnce.Do(func() {
			// Stop waits for the stream to drain, and draining is this
			// goroutine's job, so it must not block here.
			go func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.c.stopTimeout)
				defer cancel()
				if err := sess.Stop(ctx); err != nil {
					r.log.Warn("session: stop harness failed", zap.Error(err))
				}
			}()
		})
	}
	fatal := func(msg, reason string) {
		r.mu.Lock()
		r.fatal, r.closing = true, true
		r.endedLocked(reason)
		r.mu.Unlock()
		r.fail(msg)
		stop(false)
	}
	// No deadline (IMM-2201): the harness runs while it is alive. lostTick
	// reads the live view for a harness that went silent with its stream
	// still open; one whose stream closes ends the loop on its own.
	var lostTick <-chan time.Time
	// wasLost is what the last look at the live view said, so a session crossing into or out of lost wakes the listing
	// streams (IMM-2831): lost is derived at read time and no write marks the change.
	wasLost := false
	if r.c.lostTimeout > 0 && r.c.lostCheck > 0 {
		t := time.NewTicker(r.c.lostCheck)
		defer t.Stop()
		lostTick = t.C
	}
	// The provider's run cap (IMM-2201). It times the work open for this
	// session's messages, one stretch at a time:
	//   - while a turn of a message is open (TurnStarted, no TurnCompleted
	//     yet), from that turn's start; capOpen holds those turns by id. A
	//     message folded into a turn runs within it, so it counts against
	//     the same cap, and a message the harness fails at once (its turn
	//     starts and completes together) leaves the host turn's clock alone;
	//   - while a message is sent but no turn of it is open (a structured
	//     message waiting for the running query to go quiet, a prompt not
	//     yet taken up), from when that stretch began, capLimbo.
	// Nothing open, nothing timed. armCap sets the timer for the earliest
	// deadline, and runs before every turn of the loop.
	var (
		capOpen  = map[string]time.Time{}
		capLimbo time.Time
		capAt    time.Time
		capTimer *time.Timer
		capC     <-chan time.Time
	)
	stopCap := func() {
		if capTimer != nil {
			capTimer.Stop()
		}
		capTimer, capC, capAt = nil, nil, time.Time{}
	}
	defer stopCap()
	followCap := func(ev *harnessv1.AgentEvent) {
		if r.runCap <= 0 || ev == nil {
			return
		}
		if ts := ev.GetTurnStarted(); ts != nil && ts.GetTurnId() != "" && r.isPrompt(ts.GetPromptId()) {
			if _, seen := capOpen[ts.GetTurnId()]; !seen {
				capOpen[ts.GetTurnId()] = time.Now()
			}
			return
		}
		if tc := ev.GetTurnCompleted(); tc != nil {
			delete(capOpen, tc.GetTurnId())
		}
	}
	armCap := func() {
		if r.runCap <= 0 {
			return
		}
		r.mu.Lock()
		closing := r.closing
		r.mu.Unlock()
		if closing {
			// Ending already (the cap itself included): nothing to time.
			stopCap()
			return
		}
		if !r.turnOpen() {
			clear(capOpen)
			capLimbo = time.Time{}
			stopCap()
			return
		}
		var from time.Time
		if len(capOpen) > 0 {
			capLimbo = time.Time{}
			for _, t := range capOpen {
				if from.IsZero() || t.Before(from) {
					from = t
				}
			}
		} else {
			if capLimbo.IsZero() {
				capLimbo = time.Now()
			}
			from = capLimbo
		}
		at := from.Add(r.runCap)
		if capTimer != nil && at.Equal(capAt) {
			return
		}
		stopCap()
		capAt, capTimer = at, time.NewTimer(time.Until(at))
		capC = capTimer.C
	}
	// Every launch's harness has helloTimeout to say Hello (IMM-2209 for a
	// resume, which holds a resume slot until it does; IMM-2201 for a first
	// launch, which nothing else bounds before Hello).
	var helloWait <-chan time.Time
	if r.c.helloTimeout > 0 {
		t := time.NewTimer(r.c.helloTimeout)
		defer t.Stop()
		helloWait = t.C
	}
	slotOps := r.slotOps
	events, done, ended, stopReq, prompts, superseded := sess.Events(), sess.Done(), r.ctx.Done(), r.stopReq, r.promptReq, r.supersededC
	redirectReq := r.redirectReq
	helloed, interrupted := false, false
	interruptedOpen := false

	// The message queue (IMM-2017, IMM-2209). Messages are sent in the
	// order they were accepted, each with a slot of the provider's
	// (providerSlots): the session takes one for its first open turn and
	// holds it until no sent message's turn is open, and every message
	// accepted meanwhile goes at once on it. slot is the slot the open or
	// next turn holds or waits for, and slotC its ready channel while it
	// waits.
	// The slot the launch waited for is the first turn's: held from before
	// the pod existed (launchInLine), so the pump finds it granted.
	var (
		slot  = launchSlot
		slotC <-chan struct{}
	)
	defer func() { slot.release() }()
	// yields counts the dispatches waiting on a child (IMM-2654), and
	// yieldedSlot is whether the first of them gave the slot back. While
	// yields is above 0 the pump sends nothing: the turn's slot is not held,
	// and a send would take a new one for a turn that is already open.
	var (
		yields      int
		yieldedSlot bool
		// parked are the re-acquires waiting for the slot to be held.
		parked []chan slotOpResult
	)
	answerParked := func(err error) {
		for _, c := range parked {
			c <- slotOpResult{err: err}
		}
		parked = nil
	}
	// dispatch sends the first queued message, the slot granted. With
	// nothing to send (or the session ending) it gives the slot back.
	dispatch := func() error {
		// Every path that has the slot comes through here, so a wait ends in
		// exactly one running write whichever of the pump's ready branch and
		// the slot channel noticed the grant first (IMM-2413). A slot held
		// all along (a handoff, an immediate grant) stores nothing.
		r.slotGranted()
		// One directory read for every sender waiting (IMM-2023), so the
		// loop below finds each name cached.
		r.mu.Lock()
		var waiting []string
		for i := range r.prompts {
			if !r.prompts[i].sent {
				waiting = append(waiting, r.prompts[i].author)
			}
		}
		r.mu.Unlock()
		r.senderLabels(r.ctx, waiting)
		for sentAny := false; ; sentAny = true {
			if h := r.c.dispatchHook.Load(); h != nil {
				(*h)(r, "select")
			}
			r.mu.Lock()
			if r.interrupting != "" || r.compacting.id != "" {
				// A send now is cutting the turn (IMM-2026), or a compaction
				// runs (IMM-2455): nothing goes until it is over, and the
				// slot stays with this run.
				r.mu.Unlock()
				return nil
			}
			i := r.nextUnsentLocked()
			// A message with attachments is never folded into a running turn
			// (IMM-2220): it waits, and the ones behind it with it, until no
			// sent message's turn is open, and then starts a turn of its own.
			// The turn's completion gives the slot back and pumps again.
			held := i >= 0 && len(r.prompts[i].attachments) > 0 && r.turnOpenLocked()
			if i < 0 || r.closing || held {
				idle := !r.turnOpenLocked()
				r.mu.Unlock()
				if !sentAny && idle {
					slot.release()
					slot = nil
				}
				return nil
			}
			p := r.prompts[i]
			if p.fresh && !r.freshCapable {
				// An older harness would ignore the field and run the turn
				// with the session's history (IMM-2221): stop rather
				// than answer as if it had not.
				r.mu.Unlock()
				fatal(freshUnsupportedReason, "")
				return errLabPromptFailed
			}
			wire, undeliverable := promptAttachmentsWire(r.prompts[i].attachments, r.delivery)
			if undeliverable >= 0 {
				// An older harness would drop the attachment and answer the
				// text alone: fail rather than send it.
				at := r.prompts[i].attachments[undeliverable].stored
				r.mu.Unlock()
				fatal(fmt.Sprintf("the harness cannot deliver message %d's attachment %d (%s): it neither takes that type inline nor writes attachment files", r.prompts[i].n, undeliverable, at.MediaType), "")
				return errLabPromptFailed
			}
			// Sent, and still queued until the agent takes it in.
			r.prompts[i].sent = true
			p = r.prompts[i]
			// The harness holds the bytes from here; a message it never
			// took in is resent by a resume, which reads them from the store.
			r.prompts[i].attachments = dropAttachmentData(p.attachments)
			temperatureCapable := r.temperatureCapable
			r.mu.Unlock()
			var opts []hub.PromptOption
			if p.schema != nil {
				opts = append(opts, hub.WithOutputSchema(p.schema.message))
			}
			if p.temperature != nil {
				// An older harness would ignore the field and run the turn
				// at the provider's default: stop rather than answer as if
				// not.
				if !temperatureCapable {
					fatal(temperatureUnsupportedReason, "")
					return errLabPromptFailed
				}
				opts = append(opts, hub.WithTemperature(*p.temperature))
			}
			if p.fresh {
				opts = append(opts, hub.WithFresh())
			}
			if len(wire) > 0 {
				opts = append(opts, hub.WithAttachments(wire))
			}
			// The agent is told who sent it (IMM-2023); the stored text and
			// the API keep the text as sent.
			text := p.text
			if r.c.names != nil {
				text = senderPrefix(r.senderLabels(r.ctx, []string{p.author})[p.author]) + text
			}
			if h := r.c.dispatchHook.Load(); h != nil {
				(*h)(r, "send")
			}
			if err := sess.Prompt(r.ctx, p.id, text, opts...); err != nil {
				fatal("prompt: "+err.Error(), "")
				return errLabPromptFailed
			}
		}
	}
	// pump moves the queue on: once the harness has said Hello, with a
	// message not yet sent, it asks for a slot and sends every such
	// message if the slot is free; otherwise slotC fires when it is. A
	// message that arrives while a turn is open rides on the slot that
	// turn holds and goes at once (IMM-2209): the harness folds it into
	// the turn or runs it next, and holds one that needs another reply
	// format until the turn is over.
	pump := func() error {
		if !helloed {
			return nil
		}
		r.mu.Lock()
		next, closing := r.nextUnsentLocked(), r.closing
		r.mu.Unlock()
		if closing || next < 0 {
			return nil
		}
		if yields > 0 {
			return nil
		}
		if slot == nil {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), labWriteTimeout)
			slot = r.c.slots.acquire(ctx, r.provider, r.launchLimit)
			r.slotWait.Store(slot)
			cancel()
			slotC = slot.ready
		}
		select {
		case <-slot.ready:
			slotC = nil
			return dispatch()
		default:
			// Only a turn that has to wait is queued: a free slot (the
			// case above) writes nothing, so a busy provider costs one
			// write a wait and an idle one none.
			r.slotWaiting()
			return nil
		}
	}
	// handle takes one event of the harness (or one the run made in its
	// place, a compaction's expiry): it is recorded, and the queue moves on.
	handle := func(m *harnessv1.FromHarness) {
		r.record(m)
		followCap(m.GetAgentEvent())
		// A prompt the harness holds is allowed at once in Auto mode
		// (IMM-2581). A snapshot or a Hello can list prompts no event
		// announced (a reconnect), so they look too.
		if m.GetAgentEvent().GetPermissionRequested() != nil || m.GetSnapshot() != nil || m.GetHello() != nil {
			r.kickAuto()
		}
		if m.GetHello() != nil && !helloed {
			// The image is known only now (IMM-3052): an old one ignores
			// HUDDLE_REPO_CLONES. Once per run: later Hellos are reconnects.
			if n := repoClonesUnsupportedNotice(r.cloneList, m.GetHello()); n != nil {
				r.notice(*n)
			}
			// The pod is up with its volumes: list them at the start of
			// the session (IMM-3182), once per run like the clones.
			r.recordVolumeMounts()
			helloed, helloWait = true, nil
			_ = pump()
		}
		// A turn that completed gives its slot back, and the next
		// queued message goes.
		if r.takeSlotHandoff() {
			// A send now cut the turn (IMM-2026): this run keeps its slot
			// and sends what is unsent at once, into the next turn or
			// folded into it, not from a new place in the line.
			if slot != nil && slotC == nil {
				_ = dispatch()
			} else {
				_ = pump()
			}
		} else if slot != nil && slotC == nil && !r.turnOpen() {
			slot.release()
			slot = nil
			_ = pump()
		}
	}
	for events != nil || done != nil {
		armCap()
		select {
		case m, ok := <-events:
			if !ok {
				events = nil
				if err := sess.EventsErr(); err != nil {
					fatal("events: "+err.Error(), "")
				}
				r.mu.Lock()
				r.closing = true
				r.mu.Unlock()
				r.noteMissingWorktreeReport()
				continue
			}
			if r.screenUnattended(m, fatal) {
				continue
			}
			if d := m.GetDispatchRequested(); d != nil {
				// A sub-agent request (IMM-2653): served on its own
				// goroutine so this loop keeps running while it waits. Not
				// recorded: the child's session holds the prompt.
				r.serveDispatch(sess, d)
				continue
			}
			if r.serveAgents(sess, m) {
				// A list_agents, read_agent or stop_agent request (IMM-3097):
				// answered from the session's own children. Not stored.
				continue
			}
			if r.serveSkill(sess, m) {
				// A skill bundle fetch (IMM-2878): answered from the launch
				// set. Not stored.
				continue
			}
			if sl := m.GetSkillsLoaded(); sl != nil {
				// What the harness did with the launch's skills (IMM-2879):
				// logged, not stored.
				r.noteSkillsLoaded(sl)
				continue
			}
			if r.serveMCP(sess, m) {
				// An MCP list or call (IMM-2675): proxied to the remote
				// server. Not stored.
				continue
			}
			if d := m.GetDispatchDetach(); d != nil {
				// The turn that waited for a dispatch_agent call was interrupted
				// (IMM-3096): the child keeps running as a background child. Not
				// stored.
				r.detachDispatch(sess, d.GetRequestId())
				continue
			}
			if c := m.GetDispatchCancel(); c != nil {
				// A dispatch_agent call was aborted (IMM-2659): stops the child
				// that request started. Not stored.
				r.cancelDispatch(c.GetRequestId())
				continue
			}
			if b := m.GetBranchReport(); b != nil {
				// The git branch the agent works on (IMM-2952): stored for
				// the session's reads, not an event.
				r.recordBranch(b)
				continue
			}
			if o := m.GetGoalOutcome(); o != nil {
				// How the agent ended its work on the goal (IMM-3058). Not
				// stored as an event: RecordGoalOutcome stores a notice.
				r.recordGoalOutcome(o)
				continue
			}
			if gp := m.GetGoalProposal(); gp != nil {
				// A goal the agent proposes (IMM-3060). Not stored as an
				// event: RecordGoalProposal keeps it as the pending proposal
				// and stores a notice.
				r.recordGoalProposal(gp)
				continue
			}
			if c := m.GetRepoCloneReport(); c != nil {
				// What became of one linked repository's clone (IMM-3041):
				// stored as a repo_clone event for the session view.
				r.recordRepoClone(c)
				continue
			}
			if w := m.GetWorktreeReport(); w != nil {
				// What became of a child's git worktree (IMM-2656): kept for
				// the parent's result and a notice, not stored as an event.
				r.recordWorktree(w)
				continue
			}
			handle(m)
		case id := <-r.compactExpired:
			// A compaction's FINISHED did not come in time (IMM-2455): the
			// run ends it as the harness's FINISHED would, with an error.
			r.mu.Lock()
			ours := r.compacting.id == id
			r.mu.Unlock()
			if ours {
				handle(compactionExpiredEvent(id, r.c.compactDeadline))
			}
			if h := r.c.compactExpiryHook; h != nil {
				h()
			}
		case <-r.cancelKick:
			// A queued message was cancelled (IMM-2786). With nothing left to
			// send, a wait for a slot is withdrawn and a slot held for no
			// turn is given back, then the session goes idle if nothing runs.
			r.mu.Lock()
			unsent, open := r.nextUnsentLocked() >= 0, r.turnOpenLocked()
			r.mu.Unlock()
			if slot != nil && !open && !unsent {
				slot.release()
				slot, slotC = nil, nil
				r.slotWait.Store(nil)
			}
			r.settleCancelled()
			if h := r.c.cancelKickHook.Load(); h != nil {
				(*h)(r)
			}
		case <-slotC:
			slotC = nil
			_ = dispatch()
			// The slot the parked re-acquires wait for is held now.
			answerParked(nil)
		case op := <-slotOps:
			if !op.reacquire {
				// The first dispatch to wait gives the slot back, if the
				// turn holds one: granted, granted but not yet noticed, or
				// still queued after an earlier re-acquire (release also
				// leaves the line). Parked re-acquires keep waiting for the
				// next grant.
				if yields == 0 && slot != nil && r.turnOpen() {
					slot.release()
					slot, slotC, yieldedSlot = nil, nil, true
					r.slotWait.Store(nil)
					r.slotGranted()
				}
				yields++
				op.reply <- slotOpResult{}
				continue
			}
			if yields == 0 {
				op.reply <- slotOpResult{err: errSlotNotYielded}
				continue
			}
			yields--
			// Every re-acquire returns only once the slot is held, so each
			// waits for the one shared grant after the last.
			parked = append(parked, op.reply)
			if yields > 0 {
				continue
			}
			if !yieldedSlot {
				// Nothing was given back: the slot, if any, is held.
				_ = pump()
				answerParked(nil)
				continue
			}
			yieldedSlot = false
			r.mu.Lock()
			over, closing := !r.turnOpenLocked(), r.closing
			r.mu.Unlock()
			if closing || over {
				// The turn ended or was cut during the wait: it needs no
				// slot, and what was accepted meanwhile goes now.
				if closing {
					answerParked(errLabRunEnded)
					continue
				}
				_ = pump()
				answerParked(errSlotTurnOver)
				continue
			}
			// In line like any turn that asks: the back of the provider's
			// queue, never ahead of a waiter already there.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), labWriteTimeout)
			slot = r.c.slots.acquire(ctx, r.provider, r.launchLimit)
			cancel()
			r.slotWait.Store(slot)
			slotC = slot.ready
			select {
			case <-slot.ready:
			default:
				r.slotWaiting()
			}
		case req := <-prompts:
			r.mu.Lock()
			closing := r.closing
			r.mu.Unlock()
			if closing {
				req.reply <- labPromptResult{err: errLabRunEnded}
				continue
			}
			// A key this launch already holds answers with its message
			// and accepts nothing (IMM-2218). This loop is the only place
			// a launch accepts a follow-up, so of two repeats racing here
			// the first is accepted and the second finds it.
			if req.keyed.key != "" {
				m, found, err := r.keyedMessage(req.keyed)
				if err != nil {
					req.reply <- labPromptResult{err: err}
					continue
				}
				if found {
					req.reply <- labPromptResult{replay: &m}
					continue
				}
			}
			// Accepted, and sent now if the provider has a slot: the one
			// a turn in flight holds, or a free one (IMM-2209).
			p := r.accept(req.text, req.author, req.schema, req.temperature, req.fresh, req.keyed, req.attachments...)
			if h := r.c.acceptHook; h != nil {
				h()
			}
			err := pump()
			req.reply <- labPromptResult{prompt: r.promptAPI(p.N), err: err}
		case <-stopReq:
			stopReq = nil
			stop(false)
		case <-redirectReq:
			// IMM-2027: ended between turns, so the
			// resume of its queued messages runs on the new choice.
			redirectReq = nil
			stop(true)
		case <-superseded:
			// A newer launch owns the session: stop this harness, so
			// only that one writes its transcript. Nothing this run writes
			// is stored any more, its final status included.
			superseded = nil
			r.log.Warn("session superseded by a newer launch; stopping its harness", zap.Int64("generation", r.gen))
			stop(false)
		case <-helloWait:
			helloWait = nil
			r.log.Warn("session harness did not say Hello in time; stopping it", zap.Duration("hello_timeout", r.c.helloTimeout))
			if r.resumedFrom == "" {
				// A first launch: the agent never saw its message, and
				// nothing would resume it, so the session fails and
				// the message is unqueued and counted as not sent.
				fatal(fmt.Sprintf("the harness did not say Hello within %s and was stopped", r.c.helloTimeout), SessionEndNoHello)
				continue
			}
			// A resume, stopped as a launch that never said Hello: the
			// session keeps its status and queued messages, and is
			// retried after a backoff.
			r.mu.Lock()
			r.closing = true
			r.mu.Unlock()
			stop(false)
		case <-done:
			done = nil
		case <-lostTick:
			v := sess.View()
			if v.Lost != wasLost {
				wasLost = v.Lost
				r.c.listing.notify(r.projectID)
			}
			if !v.Lost || time.Since(v.LostSince) < r.c.lostTimeout {
				continue
			}
			lostTick = nil
			msg := fmt.Sprintf("the harness stopped responding (nothing arrived for %s) and was stopped", r.c.lostTimeout)
			r.log.Warn("session harness stopped responding; stopping it", zap.Duration("lost_timeout", r.c.lostTimeout), zap.Time("lost_since", v.LostSince))
			if r.turnOpen() {
				// The turn cannot complete: it fails, as one whose harness
				// exited does.
				fatal(msg, SessionEndLost)
				continue
			}
			// Between turns nothing is lost: the session ends idle,
			// resumable, its queued messages kept (IMM-2209).
			r.mu.Lock()
			r.closing = true
			r.endedLocked(SessionEndLost)
			r.counter.addError(r.scrub.text(msg))
			r.mu.Unlock()
			stop(false)
		case <-capC:
			capC = nil
			r.log.Info("session reached its provider's run cap; stopping its harness", zap.Duration("run_cap", r.runCap), zap.Int("open_turns", len(capOpen)))
			fatal(fmt.Sprintf("the provider's run cap of %s was reached", r.runCap), SessionEndRunCap)
		case <-ended:
			ended = nil
			if base.Err() != nil {
				// Mid-turn if a turn is open now: the harness fails it as
				// it stops, so it is not open by the time it has gone.
				interrupted, interruptedOpen = true, r.turnOpen()
				if !r.singleReply {
					// The server is going away (IMM-2635): name it, so the
					// relaunch keeps the permission mode. A reason already
					// set (lost, OOM, run cap) is kept.
					r.mu.Lock()
					r.endedLocked(SessionEndRollout)
					r.mu.Unlock()
				}
			} else {
				// This run's own context, not the server's: someone ended
				// the session on purpose, so it ends stopped, as a
				// user's stop does, and one already ending for another
				// reason keeps that ending (IMM-2156). stopped always
				// means ended intentionally, failed that something broke.
				r.requestStop()
			}
			stop(false)
		}
	}
	if e := exitErrOf(sess); runtime.IsOutOfMemory(e) {
		// Name it whatever else ended the run: a person who sees "failed"
		// must be able to learn it ran out of memory (IMM-2619).
		r.mu.Lock()
		r.endReason = SessionEndOutOfMemory
		text := outOfMemoryText
		if helloed && !r.fatal && !r.userStopped && !r.singleReply {
			// It will end interrupted (IMM-3202): say a message resumes it.
			text = outOfMemoryResumableText
		}
		r.counter.addError(r.scrub.text(text))
		r.mu.Unlock()
		r.log.Warn("session harness ran out of memory", zap.String("image", r.spec.Image), zap.Error(e))
	}
	if !helloed && !interrupted {
		reason := "the harness ended before it said Hello"
		if e := exitErrOf(sess); e != nil {
			reason += ": " + e.Error()
		}
		r.fail(reason)
		r.mu.Lock()
		byPerson := r.userStopped
		r.mu.Unlock()
		if !byPerson {
			// Not a silent hang (IMM-2483): an image that will not pull, or
			// that starts but breaks the harness contract, says so on the
			// session.
			r.launchFailed(reason)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// Between turns means no sent message's turn is open; a message that
	// only waits to be sent (IMM-2017) loses nothing when the harness goes.
	open := r.turnOpenLocked()
	// A message the agent never took in stays queued (IMM-2209) unless a
	// person or an error ended the session; then it is never sent
	// (finish unqueues it).
	if n := r.untakenCountLocked(); n > 0 && (r.userStopped || r.fatal) {
		r.counter.addError(fmt.Sprintf("%d queued message(s) were not sent before the conversation ended", n))
	}
	if r.singleReply {
		return r.singleReplyEndLocked(interrupted)
	}
	switch {
	case interrupted && (open || interruptedOpen):
		return SessionInterrupted
	case r.userStopped:
		return SessionStopped
	case helloed && !r.fatal && runtime.IsInfraKilled(exitErrOf(sess)):
		// The cluster killed the harness (IMM-3202), mid-turn or between
		// turns: the transcript is intact, so it is resumable like a
		// server restart. The message that was open stays unanswered.
		r.endedLocked(SessionEndInfraKilled)
		text := infraKilledText
		if runtime.IsOutOfMemory(exitErrOf(sess)) {
			text = outOfMemoryResumableText
		}
		r.noticeLocked(SessionNotice{Code: NoticeInfraKilled, Text: text})
		return SessionInterrupted
	case !helloed && !interrupted && !r.fatal && r.resumedFrom != "":
		// A resume whose harness never said Hello: the agent saw nothing.
		return r.resumedFrom
	case r.fatal || (!helloed && !interrupted):
		return SessionFailed
	case open:
		r.counter.addError("the harness ended before the message's turn completed")
		return SessionFailed
	}
	// Between turns: a redirect, the harness ending on its own, or the
	// server shutting down. Nothing was lost, so it can be resumed.
	return SessionIdle
}

// singleReplyEndLocked is a single-reply session's final status
// (IMM-2222). It is never idle or interrupted, since every message to it is
// refused and so nothing could resume it: stopped once its turn completed
// (however the harness then ended) or when someone stopped it, else failed,
// the caller retrying from its own side. An unattended session whose
// turn failed for an ask or a tool attempt (IMM-2217) ends failed even
// though that turn completed: the violation wins. A shutdown before the turn
// completed says so in the end reason; the deadline and the runner's own
// errors have already set theirs. r.mu must be held.
func (r *sessionRun) singleReplyEndLocked(interrupted bool) string {
	switch {
	case r.unattendedViolated:
		r.counter.addError("the single-reply conversation is unattended, and its turn failed for a tool attempt or an ask")
		return SessionFailed
	case len(r.prompts) > 0 && r.prompts[0].done:
		r.endedLocked(LabEndStopped)
		return SessionStopped
	case r.userStopped:
		return SessionStopped
	case interrupted:
		r.endedLocked(SessionEndInterrupted)
	}
	r.counter.addError("the single-reply conversation ended before its turn completed")
	return SessionFailed
}

// accept records a message from by (created_by), queued until the agent
// takes it in, and returns it. Its row is stored at once, sent_at being when
// it was accepted. The first message of a launch, and one accepted between
// turns, write the running status; one sent during a turn does not need
// to. schema is the message's output schema (IMM-2191), nil for an
// unstructured message, temp its temperature (IMM-2219), nil for the
// provider's default, fresh whether it asks for a fresh turn (IMM-2221),
// k its idempotency key (IMM-2218), and attachments its attachments
// (IMM-2220).
func (r *sessionRun) accept(text, by string, schema *outputSchema, temp *float64, fresh bool, k keyedSend, attachments ...promptAttachment) LabPrompt {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.nBase + 1
	for _, q := range r.prompts {
		n = max(n, q.n+1)
	}
	p := labPrompt{n: n, id: fmt.Sprintf("conv-%s-%d", r.idStr, n), text: text, sentAt: r.c.now(), author: by, queued: true, schema: schema, temperature: temp, fresh: fresh, attachments: attachments,
		key: k.key, hash: k.hash}
	var stored []byte
	if schema != nil {
		stored = schema.raw
	}
	// A run waiting for its provider's slot is between turns too, but it is
	// not running: it stays queued until slotGranted (IMM-2445).
	running := (len(r.prompts) == 0 || !r.inFlight) && !r.waitingSlot
	r.prompts = append(r.prompts, p)
	r.inFlight = true
	r.ops = append(r.ops, sessionOp{insert: &sqlc.InsertSessionMessageParams{
		SessionID: r.id, Generation: r.gen, N: int32(n), PromptID: p.id, Prompt: p.text,
		SentAt: pgtype.Timestamptz{Time: p.sentAt, Valid: true}, CreatedBy: by, OutputSchema: stored,
		Attachments:    attachmentsJSON(attachments),
		Temperature:    float8(temp),
		Fresh:          fresh,
		IdempotencyKey: pgtype.Text{String: k.key, Valid: k.key != ""}, RequestHash: k.hash,
	}})
	if running {
		r.ops = append(r.ops, r.statusOpLocked(SessionRunning))
	}
	return p.api()
}

// promptAPI is this launch's message n as of now.
func (r *sessionRun) promptAPI(n int) LabPrompt {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.prompts {
		if r.prompts[i].n == n {
			return r.prompts[i].api()
		}
	}
	return LabPrompt{}
}

// nextUnsentLocked is the index of the message to send next: of those not
// sent to the harness yet, the one with the highest priority (IMM-2025),
// the earliest of them on a tie; or -1. r.mu must be held.
func (r *sessionRun) nextUnsentLocked() int {
	next := -1
	for i := range r.prompts {
		if !r.prompts[i].sent && (next < 0 || r.prompts[i].priority > r.prompts[next].priority) {
			next = i
		}
	}
	return next
}

// Why "process next" cannot move a message (IMM-2025).
var (
	errNoSuchMessage = errors.New("no such message")
	// errMessageNotQueued: the agent took the message in, or it was never
	// sent (the session was stopped or failed first).
	errMessageNotQueued = errors.New("the message is not queued: the agent has already taken it in, or it was never sent")
	// errMessageSent: the harness already holds the message, and the
	// protocol cannot take it back.
	errMessageSent = errors.New("the message is already with the agent, which holds it until it takes it in; it can no longer be moved")
)

// processNext puts queued message n at the top of the session's queue
// (IMM-2025): it is sent before every message accepted earlier that is not
// sent yet, and, when the session is waiting for a slot under its
// provider's concurrency limit, the wait moves to the front of the
// provider's line. A message already first changes nothing, so a repeat
// answers the same. A message the harness already holds is not moved
// (errMessageSent), nor one the agent took in or that was never sent
// (errMessageNotQueued), nor any message once the session is ending
// (errSessionEnded). The new order is stored, so a resume keeps it.
func (r *sessionRun) processNext(n int) (ConversationMessage, error) {
	r.mu.Lock()
	if r.closing {
		r.mu.Unlock()
		return ConversationMessage{}, errSessionEnded
	}
	idx, err := r.movablePromptLocked(n)
	if err != nil {
		r.mu.Unlock()
		return ConversationMessage{}, err
	}
	if r.interrupting != "" {
		// A send now is cutting the turn: a move now could outrank the
		// message it chose, so it waits (IMM-2026).
		r.mu.Unlock()
		return ConversationMessage{}, errSendNowBusy
	}
	p := &r.prompts[idx]
	if r.nextUnsentLocked() != idx {
		top := p.priority
		for i := range r.prompts {
			if !r.prompts[i].sent {
				top = max(top, r.prompts[i].priority)
			}
		}
		p.priority = top + 1
		r.ops = append(r.ops, sessionOp{priority: &sqlc.SetSessionMessagePriorityParams{
			SessionID: r.id, Generation: r.gen, N: int32(n), Priority: p.priority,
		}})
	}
	out := sessionMessageFromPrompt(p.api())
	r.mu.Unlock()
	// The wait for a provider slot is per session, so moving it up the
	// line serves this message sooner. Done on a repeat too: the line may
	// have moved on since.
	r.slotWait.Load().promote()
	return out, nil
}

// Why a queued message cannot be cancelled (IMM-2786), besides the reasons
// process next has.
var errCancelSingleReply = errors.New("a single-reply conversation cannot drop its only message; stop the conversation instead")

// cancelQueued cancels queued message n, which the harness does not hold yet
// (IMM-2786): it is stored as a failed message with failure "cancelled" and
// is never sent, so its row, its place in the numbering and the history stay.
// Refusals are those of process next (errNoSuchMessage, errMessageNotQueued,
// errMessageSent, errSessionEnded, errSendNowBusy) and errCancelSingleReply.
// The drive loop is told, to give back a slot nothing needs and to settle the
// session idle.
func (r *sessionRun) cancelQueued(n int) (ConversationMessage, error) {
	r.mu.Lock()
	if r.closing {
		r.mu.Unlock()
		return ConversationMessage{}, errSessionEnded
	}
	idx, err := r.movablePromptLocked(n)
	if err != nil {
		r.mu.Unlock()
		return ConversationMessage{}, err
	}
	switch {
	case r.interrupting != "":
		// A send now is cutting the turn for a message it chose: it waits.
		r.mu.Unlock()
		return ConversationMessage{}, errSendNowBusy
	case r.singleReply:
		r.mu.Unlock()
		return ConversationMessage{}, errCancelSingleReply
	}
	p := &r.prompts[idx]
	now := r.c.now()
	// Marked sent so nothing picks it as the next to send, and done and
	// failed so it is a settled message, never an open one.
	p.sent, p.withdrawn = true, true
	p.done, p.ok, p.queued, p.completedAt = true, false, false, now
	p.failure, p.turnError, p.turnID = failureCancelled, cancelledQueuedError, ""
	r.ops = append(r.ops, sessionOp{complete: &sqlc.CompleteSessionMessageParams{
		SessionID: r.id, Generation: r.gen, N: int32(p.n),
		CompletedAt: pgtype.Timestamptz{Time: now, Valid: true},
		Success:     pgtype.Bool{Bool: false, Valid: true},
		Error:       cancelledQueuedError,
		Failure:     failureCancelled,
	}})
	out := sessionMessageFromPrompt(p.api())
	r.mu.Unlock()
	select {
	case r.cancelKick <- struct{}{}:
	default:
	}
	return out, nil
}

// cancelledQueuedError is the error a cancelled queued message is stored with.
const cancelledQueuedError = "cancelled before it was sent"

// settleCancelled puts the session idle after a queued message was cancelled
// when nothing else is open: no message of it is unsent or in a turn, no
// turn of the harness's own runs, and nothing holds the run (a compaction, a
// cut). What waited on a provider slot for it stops waiting, so the stored
// status moves from queued to idle.
func (r *sessionRun) settleCancelled() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closing || r.harnessTurn != "" || r.compacting.id != "" || r.interrupting != "" {
		return
	}
	for i := range r.prompts {
		if !r.prompts[i].done {
			return
		}
	}
	if !r.inFlight && !r.waitingSlot {
		return
	}
	r.inFlight, r.waitingSlot = false, false
	r.ops = append(r.ops, r.statusOpLocked(SessionIdle))
}

// movablePromptLocked is the index of message n, which must be one of this
// launch's, queued and not yet sent to the harness: what "process next" and
// "send now" can move. r.mu must be held.
func (r *sessionRun) movablePromptLocked(n int) (int, error) {
	idx := -1
	for i := range r.prompts {
		if r.prompts[i].n == n {
			idx = i
			break
		}
	}
	if idx < 0 {
		for _, m := range r.priorMessages {
			if m.N == n {
				return -1, errMessageNotQueued
			}
		}
		return -1, errNoSuchMessage
	}
	switch p := r.prompts[idx]; {
	case !p.queued:
		return -1, errMessageNotQueued
	case p.sent:
		return -1, errMessageSent
	}
	return idx, nil
}

// turnOpenLocked reports whether a message sent to the harness has not
// completed: its turn is open, or the agent has not taken it in yet.
// r.mu must be held.
func (r *sessionRun) turnOpenLocked() bool {
	for i := range r.prompts {
		if r.prompts[i].sent && !r.prompts[i].done {
			return true
		}
	}
	return false
}

// openTurnHasImageLocked reports whether a message of a turn that is open
// carried an image attachment (IMM-2718). Only the attachments' kept
// descriptions are read, never their bytes. r.mu must be held.
func (r *sessionRun) openTurnHasImageLocked() bool {
	for i := range r.prompts {
		if r.prompts[i].sent && !r.prompts[i].done {
			for _, at := range r.prompts[i].attachments {
				if imageMediaTypes[at.stored.MediaType] {
					return true
				}
			}
		}
	}
	return false
}

// untakenCountLocked is how many messages the agent never took in and did
// not answer: queued, or failed before it read them (the harness failing
// what it holds as it stops). r.mu must be held.
func (r *sessionRun) untakenCountLocked() int {
	n := 0
	for i := range r.prompts {
		if p := r.prompts[i]; p.consumedAt.IsZero() && !(p.done && p.ok) && !p.withdrawn {
			n++
		}
	}
	return n
}

// queuedCountLocked is how many messages the agent has not taken in, sent
// to the harness or not (IMM-2209). r.mu must be held.
func (r *sessionRun) queuedCountLocked() int {
	n := 0
	for i := range r.prompts {
		if r.prompts[i].queued {
			n++
		}
	}
	return n
}

func (r *sessionRun) turnOpen() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.turnOpenLocked()
}

// statusOpLocked is a status write with the summary as of now. r.mu must
// be held.
func (r *sessionRun) statusOpLocked(status string) sessionOp {
	return sessionOp{status: &sqlc.SetSessionStatusParams{
		ID: r.id, Generation: r.gen, Status: status, Summary: r.summaryJSONLocked(),
	}}
}

// slotWaiting stores queued: the run's next turn has to wait for its
// provider's slot (IMM-2413). It goes through the ordered status writes
// like the others, so it never lands after the final status, which finish
// writes once the writer has flushed everything. Nothing is queued once the
// run is ending, and a wait already stored is not stored again.
func (r *sessionRun) slotWaiting() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.waitingSlot || r.closing {
		return
	}
	r.waitingSlot = true
	r.ops = append(r.ops, r.statusOpLocked(SessionQueued))
}

// slotWaitingNow reports whether the run's next turn waits for a slot.
func (r *sessionRun) slotWaitingNow() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.waitingSlot
}

// slotGranted stores running again when a turn that waited has its slot
// (IMM-2413). A grant that was immediate never waited, so it stores
// nothing. Nothing is stored once the run is ending: the final status
// follows.
func (r *sessionRun) slotGranted() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.waitingSlot {
		return
	}
	r.waitingSlot = false
	if r.closing {
		return
	}
	r.ops = append(r.ops, r.statusOpLocked(SessionRunning))
}

// requestStop asks the session to stop. It reports false when it is
// already ending.
func (r *sessionRun) requestStop() bool {
	return r.requestStopMarked(nil) == stopAccepted
}

// stopVerdict is what a stop request came to.
type stopVerdict int

const (
	stopAccepted        stopVerdict = iota // the stop was accepted
	stopFinished                           // the run had already ended
	stopAlreadyStopping                    // a person's stop is under way
	stopAlreadyEnding                      // the run is closing normally
)

// requestStopMarked is requestStop that calls mark, when the stop is
// accepted, under the run's own lock: the mark and the decision are one step
// (IMM-3102). mark may take the agent registry's lock, a leaf (sessionagents.go).
func (r *sessionRun) requestStopMarked(mark func()) stopVerdict {
	r.mu.Lock()
	if mark != nil {
		// A run that ended is not stopped or marked: its result stands.
		select {
		case <-r.finished:
			r.mu.Unlock()
			return stopFinished
		default:
		}
	}
	ok := r.requestStopLocked()
	if !ok {
		v := stopAlreadyEnding
		if r.userStopped {
			v = stopAlreadyStopping
		}
		r.mu.Unlock()
		return v
	}
	r.childrenStopping = true
	if mark != nil {
		mark()
	}
	r.mu.Unlock()
	// Asked at once, so a child does not wait for the parent's harness to
	// finish stopping (IMM-2652); stopChildren, when the run ends, waits.
	for _, ch := range r.c.activeChildrenOf(r.idStr) {
		ch.requestStop()
	}
	return stopAccepted
}

// activeChildrenOf are the runs in flight here that session parent
// started (IMM-2652).
func (c *sessionRunner) activeChildrenOf(parent string) []*sessionRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activeChildrenLocked(parent)
}

// activeDescendantsOf are the runs in flight here below session id at any
// depth (children, grandchildren, ...).
func (c *sessionRunner) activeDescendantsOf(id string) []*sessionRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*sessionRun
	seen := map[string]bool{id: true}
	queue := []string{id}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		for _, r := range c.activeChildrenLocked(next) {
			if !seen[r.idStr] {
				seen[r.idStr] = true
				out = append(out, r)
				queue = append(queue, r.idStr)
			}
		}
	}
	return out
}

func (c *sessionRunner) activeChildrenLocked(parent string) []*sessionRun {
	var out []*sessionRun
	for _, r := range c.active {
		if r.parentID == parent {
			out = append(out, r)
		}
	}
	return out
}

// stopChildren stops every live child of the run and waits until none is,
// then closes the run to new children. A child that is not in flight (it
// finished, was stopped or failed) is not touched. Passes repeat for a child
// that launched while the last was waiting.
//
// The wait for each child is bounded at twice the harness stop timeout: a
// child whose run never finishes must not hold its parent in flight forever.
// On the bound the child is named in a notice on the parent and in the log,
// and the parent ends; the child's own context is cancelled so its run still
// winds down on its own. For IMM-2653 (dispatch): a parent's wait for a
// child's result must also select on that child's own stopReq and ctx, so a
// stopped child answers the wait instead of leaving it for this bound.
func (r *sessionRun) stopChildren() {
	r.mu.Lock()
	r.childrenStopping = true
	r.mu.Unlock()
	gaveUp := map[string]bool{}
	for {
		r.c.mu.Lock()
		var kids []*sessionRun
		for _, ch := range r.c.activeChildrenLocked(r.idStr) {
			if !gaveUp[ch.idStr] {
				kids = append(kids, ch)
			}
		}
		if len(kids) == 0 {
			r.childrenClosed = true
			r.c.mu.Unlock()
			return
		}
		r.c.mu.Unlock()
		for _, ch := range kids {
			ch.requestStop()
		}
		for _, ch := range kids {
			t := time.NewTimer(2 * r.c.stopTimeout)
			select {
			case <-ch.finished:
				t.Stop()
			case <-t.C:
				gaveUp[ch.idStr] = true
				ch.cancel()
				r.log.Error("session: a child did not stop; the parent ends without it", zap.String("child_id", ch.idStr))
				r.notice(SessionNotice{Code: NoticeChildNotStopped,
					Text: "A child conversation (" + ch.idStr + ") did not stop in time; this conversation ended without waiting for it."})
			}
		}
	}
}

// NoticeChildNotStopped is the notice of a parent that ended while a child's
// run had not finished stopping (IMM-2652).
const NoticeChildNotStopped = "child_not_stopped"

// parentIDOf is the id of the session that started row, empty for a root.
func parentIDOf(row sqlc.Session) string {
	if !row.ParentSessionID.Valid {
		return ""
	}
	return uuidString(row.ParentSessionID)
}

// requestStopLocked is requestStop with r.mu held.
func (r *sessionRun) requestStopLocked() bool {
	if (r.closing && !r.redirecting) || r.userStopped {
		return false
	}
	r.userStopped, r.closing = true, true
	r.markStoppingLocked()
	r.endedLocked(LabEndStopped)
	close(r.stopReq)
	return true
}

// markStoppingLocked notes that a stop has been accepted, once (IMM-2263).
// r.mu must be held.
func (r *sessionRun) markStoppingLocked() {
	if !r.stopping {
		r.stopping, r.stoppingSince = true, r.c.now()
		// The lists show Stopping from this moment, though nothing is stored yet (IMM-2649). In a goroutine: the
		// wake may look a project's organization up, and r.mu is held.
		go r.c.listing.notify(r.projectID)
	}
}

// stoppingNow reports whether a stop has been accepted and the run is not
// yet gone, and since when.
func (r *sessionRun) stoppingNow() (bool, time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopping, r.stoppingSince
}

func (r *sessionRun) endedLocked(reason string) {
	if r.endReason == "" {
		r.endReason = reason
	}
}

// sendPrompt hands a follow-up message, sent by by (created_by) with schema
// (nil: unstructured), to the run goroutine and waits for it to be sent or
// refused.
func (r *sessionRun) sendPrompt(ctx context.Context, text, by string, schema *outputSchema) (LabPrompt, error) {
	return r.sendMessage(ctx, text, by, schema, nil, false)
}

// sendMessage is sendPrompt with the message's temperature (IMM-2219), nil
// for the provider's default, fresh whether it asks for a fresh turn
// (IMM-2221), and its attachments (IMM-2220).
func (r *sessionRun) sendMessage(ctx context.Context, text, by string, schema *outputSchema, temp *float64, fresh bool, attachments ...promptAttachment) (LabPrompt, error) {
	res, err := r.send(ctx, labPromptReq{text: text, author: by, schema: schema, temperature: temp, fresh: fresh, attachments: attachments})
	if err != nil {
		return LabPrompt{}, err
	}
	return res.prompt, res.err
}

// send hands req to the run goroutine and waits for its answer. err is
// errLabRunEnded when the run has ended, or ctx's error; a request whose
// ctx ends after the run took it may still have been accepted, and a
// repeat with its idempotency key then finds it (IMM-2218).
func (r *sessionRun) send(ctx context.Context, req labPromptReq) (labPromptResult, error) {
	res, _, err := r.sendTaken(ctx, req)
	return res, err
}

// sendTaken is send, also reporting whether the run may have accepted the
// message (IMM-2220): true once the run has the request, unless it
// answered that it was ending. A request that stops waiting for the
// answer (ctx) after the handoff reports true, since the run accepts it
// regardless, and then the message's attachments are the run's.
func (r *sessionRun) sendTaken(ctx context.Context, req labPromptReq) (labPromptResult, bool, error) {
	req.reply = make(chan labPromptResult, 1)
	select {
	case r.promptReq <- req:
	case <-r.finished:
		return labPromptResult{}, false, errLabRunEnded
	case <-ctx.Done():
		return labPromptResult{}, false, ctx.Err()
	}
	select {
	case res := <-req.reply:
		return res, !errors.Is(res.err, errLabRunEnded), nil
	case <-ctx.Done():
		return labPromptResult{}, true, ctx.Err()
	}
}

// NoticeInfraKilled is the notice of a session whose harness the cluster
// stopped (IMM-3202).
const NoticeInfraKilled = "infra_killed"

const outOfMemoryResumableText = "The agent ran out of memory (the container was killed at its memory limit). Nothing was lost: send a message to resume it. If it keeps happening, the harness image's memory limit needs raising."

const infraKilledText = "The agent was stopped by the cluster (it ran out of memory or its node evicted it). Nothing was lost: send a message to resume it."

// notice queues a server notice for storage as the session's next
// event (kind "notice", SessionNotice), and logs it.
func (r *sessionRun) notice(n SessionNotice) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.noticeLocked(n)
}

// noticeLocked is notice with r.mu held.
func (r *sessionRun) noticeLocked(n SessionNotice) {
	body, err := json.Marshal(map[string]SessionNotice{"notice": n})
	if err != nil {
		return
	}
	r.log.Warn("session: "+n.Text, zap.String("notice", n.Code))
	now := r.c.now()
	r.seq++
	r.pending = append(r.pending, sessionEvent{seq: r.seq, receivedAt: now, kind: noticeEventKind, event: body})
}

// NoticeRepoWorkspaceQuota is the notice of a launch whose repository
// workspace the agents namespace's storage quota refused (IMM-3136), so /repos
// is not mounted.
const NoticeRepoWorkspaceQuota = "repo_workspace_quota"

// repoWorkspaceResult is what the driver made of the launch's repository
// workspace claim (runtime.RepoWorkspace.Result). A claim mounted is not
// released any more, so the released mark is cleared (a resume after the sweep
// released it made a fresh one); one the storage quota refused gets a notice
// that names the quota rather than leaving only the harness's generic report
// that /repos is not mounted.
func (r *sessionRun) repoWorkspaceResult(mounted bool, err error) {
	if mounted {
		if s, ok := r.c.store.(interface {
			ClearSessionReposReleased(ctx context.Context, id pgtype.UUID) error
		}); ok {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), labWriteTimeout)
			defer cancel()
			if cerr := s.ClearSessionReposReleased(ctx, r.id); cerr != nil {
				r.log.Warn("session: clear the released repository workspace mark failed", zap.Error(cerr))
			}
		}
		return
	}
	if volumes.IsQuotaExceeded(err) && r.c.repoQuotaText != nil {
		r.notice(SessionNotice{Code: NoticeRepoWorkspaceQuota, Text: r.c.repoQuotaText()})
	}
}

// NoticeLaunchFailed is the notice of a launch whose harness never said
// Hello (IMM-2483): its pod was refused, its image would not pull, it
// exited, or it ran without saying Hello. The text names the image and why.
const NoticeLaunchFailed = "launch_failed"

// launchFailed stores the notice of a launch that did not start, naming its
// image and why (the driver's exit status when it gave one). Only a reason
// that points at the image (imageFault) gets the harness-contract hint;
// any other, a Kubernetes API error or a quota say, is named without
// blaming the image. r.mu must not be held.
func (r *sessionRun) launchFailed(why string) {
	text := fmt.Sprintf("The agent did not start (image %s): %s.", r.spec.Image, why)
	if volumeAffinityConflict(why) {
		// Waiting never helps: the pod's volumes are pinned to different
		// nodes (IMM-2978), so do not send the person to wait.
		r.log.Warn("session: harness pod volume node-affinity conflict", zap.String("reason", r.scrub.text(why)))
		text = volumeAffinityText
		if r.subscription != "" {
			text += volumeAffinitySubscriptionText
		}
	} else if unschedulable(why) {
		// The scheduler's node-by-node reasons mean nothing to a person
		// and say nothing about their image (IMM-2723): name the cause and
		// the remedy, and keep the detail in the log.
		r.log.Warn("session: harness pod unschedulable", zap.String("reason", r.scrub.text(why)))
		text = outOfRoomText
	} else if imageFault(why) {
		text = fmt.Sprintf("The agent did not start on image %s: %s. The image must be pullable from the registry and keep the harness contract (built FROM the stock harness image, entrypoint unchanged, runnable as uid 10001).", r.spec.Image, why)
	}
	r.notice(SessionNotice{Code: NoticeLaunchFailed, Text: r.scrub.text(text)})
}

// imageFaults are the reasons, as the kube driver words them, that point
// at the image itself: a pull that failed (the start deadline's "image
// pull:" pending reason always carries one of the first four), a container
// the runtime could not create from it, or an image the driver refuses.
var imageFaults = []string{"ErrImagePull", "ImagePullBackOff", "InvalidImageName", "ErrImageNeverPull", "CreateContainerError", "kube: image "}

// outOfRoomText is the notice of a harness pod the cluster had no room for.
const outOfRoomText = "The agent did not start: the cluster is out of room; try again in a few minutes."

// volumeAffinityText is the notice of a harness pod whose volumes are
// pinned to different nodes, so no node can take it (IMM-2978).
const volumeAffinityText = "The agent did not start: the session's storage is on different nodes, so no node can run it. Waiting will not fix it."

// volumeAffinitySubscriptionText is appended for a session on a subscription,
// whose sign-in volume is the usual pinned one (IMM-2969).
const volumeAffinitySubscriptionText = " Delete and re-add the subscription: that moves its sign-in to storage any node can use."

// volumeAffinityReasons are the scheduler's wordings of a volume node-affinity conflict.
var volumeAffinityReasons = []string{"didn't match PersistentVolume's node affinity", "volume node affinity conflict"}

// capacityReasons are scheduler clauses that mean real capacity pressure; a
// message carrying one of them is out of room even if it also names affinity
// (a volume pinned to a full node), because waiting can fix it.
var capacityReasons = []string{"Insufficient", "Too many pods", "untolerated taint"}

// volumeAffinityConflict reports whether why is an unschedulable launch whose
// scheduler message names a volume node-affinity conflict and no capacity clause.
func volumeAffinityConflict(why string) bool {
	if !unschedulable(why) {
		return false
	}
	for _, f := range capacityReasons {
		if strings.Contains(why, f) {
			return false
		}
	}
	for _, f := range volumeAffinityReasons {
		if strings.Contains(why, f) {
			return true
		}
	}
	return false
}

// unschedulable reports whether why, a launch's failure, is the kube
// driver's pending reason for a pod no node would take ("unschedulable:
// <reason>: <scheduler message>", harness/runtime/kube pendingReason).
func unschedulable(why string) bool {
	return strings.Contains(why, ": unschedulable: ") || strings.HasPrefix(why, "unschedulable: ")
}

// imageFault reports whether why, a launch's failure, points at its image.
func imageFault(why string) bool {
	for _, f := range imageFaults {
		if strings.Contains(why, f) {
			return true
		}
	}
	return false
}

// outOfMemoryText is the summary error of a harness killed for memory.
const outOfMemoryText = "the agent ran out of memory (the container was killed at its memory limit); ask an administrator to raise the harness image's memory limit"

// exitErrOf is the harness's exit status when sess reports one
// (hub.Session.ExitErr), else nil.
func exitErrOf(sess LabSession) error {
	if e, ok := sess.(interface{ ExitErr() error }); ok {
		return e.ExitErr()
	}
	return nil
}

// noticeEventKind is the stored kind of a server notice.
const noticeEventKind = "notice"

// record counts m, queues it for storage and follows the messages' turns.
// It reports true when the latest message's turn completed, so the
// session now waits for the next one.
func (r *sessionRun) record(m *harnessv1.FromHarness) bool {
	now := r.c.now()
	m, structured := r.settleTurn(m)
	if tf := m.GetAgentEvent().GetToolFinished(); tf != nil && tf.GetStatus() == harnessv1.ToolStatus_SUCCEEDED && strings.Contains(tf.GetOutput(), "/pull/") {
		// A pull request URL a tool printed (IMM-2954), kept for display.
		r.recordReportedPullRequest(tf.GetOutput())
	}
	body, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(scrubNested(m, r.scrub))
	if err != nil {
		body = []byte(`{}`)
	}
	body = r.scrub.json(body)
	r.mu.Lock()
	defer r.mu.Unlock()
	// A capability error counts against images only while a turn that
	// carried one is open: a text-only turn's error is not about images.
	if r.openTurnHasImageLocked() {
		r.c.noteCapabilityError(r.provider, r.model, m)
	}
	if pe := m.GetAgentEvent().GetProviderError(); pe != nil && r.subscription != "" {
		// A failed login or a plan limit (IMM-2958): acted on off the lock,
		// since the notice is stored through it.
		go r.noteSubscriptionError(pe)
	}
	r.seq++
	r.pending = append(r.pending, sessionEvent{seq: r.seq, receivedAt: now, kind: labEventKind(m), event: body})
	if len(r.pending) >= labBatch {
		select {
		case r.flushNow <- struct{}{}:
		default:
		}
	}
	if !r.keepsQueuedLocked(m.GetAgentEvent().GetTurnCompleted()) {
		// A message kept queued through a stop never ran: its failure is
		// not a turn of the session, nor an error.
		r.counter.add(m, r.scrub)
	}
	if h := m.GetHello(); h != nil {
		if r.harnessTurn != "" {
			// A harness that says Hello again (a reconnect) lost the turn
			// it was running; its completion will not come.
			r.endHarnessTurnLocked()
		}
		if !r.helloed {
			close(r.helloC)
		}
		r.helloed = true
		r.structuredCapable = h.GetCapabilities().GetStructuredOutput()
		r.temperatureCapable = h.GetCapabilities().GetTemperature()
		r.consumedCapable = h.GetCapabilities().GetPromptConsumed()
		r.freshCapable = h.GetCapabilities().GetFreshTurns()
		r.interruptCapable = h.GetCapabilities().GetInterruptTurn()
		r.dispatchBackgroundDefault.Store(h.GetCapabilities().GetDispatchBackgroundDefault())
		r.compactCapable = h.GetCapabilities().GetCompactContext()
		r.delivery = deliveryFromHello(h.GetCapabilities(), r.providerInline)
	}
	if pc := m.GetAgentEvent().GetPromptConsumed(); pc != nil {
		r.consumeLocked(r.promptIndexLocked(pc.GetPromptId()), now)
	}
	if cu := m.GetAgentEvent().GetContextUsage(); cu != nil {
		r.contextFill = contextFrom(cu, now)
	}
	// A compaction a person asked for that is over leaves the session
	// idle again when nothing waits (IMM-2455).
	compacted := r.followCompactionLocked(m.GetAgentEvent()) && !r.inFlight
	r.followReplyLocked(m.GetAgentEvent())
	idle := r.followTurnLocked(m.GetAgentEvent(), now, r.scrub.json(structured))
	return (idle || compacted) && !r.closing
}

// settleTurn is m, with a TurnCompleted settled against its message's
// output schema (settleStructuredTurn), and the turn's structured value. A
// rewritten completion is a copy in a copy of m: m may be shared with the
// hub. Every other m is returned as it is.
func (r *sessionRun) settleTurn(m *harnessv1.FromHarness) (*harnessv1.FromHarness, json.RawMessage) {
	tc := m.GetAgentEvent().GetTurnCompleted()
	if tc == nil {
		return m, nil
	}
	r.mu.Lock()
	var schema *outputSchema
	if i := r.promptIndexLocked(tc.GetPromptId()); i >= 0 {
		schema = r.prompts[i].schema
	}
	capable := r.structuredCapable
	byPerson := r.userStopped
	cancelled := r.cancelled
	r.mu.Unlock()
	settled := r.settleUnattended(tc, settleStructuredTurn(schema, tc, capable))
	if settled.tc.GetFailure() == harnessv1.TurnFailure_TURN_FAILURE_STOPPED && !byPerson {
		// The harness says it was stopped; only Huddle knows by whom. Not a
		// person: Huddle ended it itself, so the turn was interrupted.
		out := proto.Clone(settled.tc).(*harnessv1.TurnCompleted)
		out.Failure = harnessv1.TurnFailure_TURN_FAILURE_INTERRUPTED
		settled.tc = out
	}
	// A person's cancel of this turn (IMM-2452): stored as cancelled, with
	// who and when; a cancellation the harness sent is dropped.
	settled.tc = settleCancelled(settled.tc, cancelled)
	if settled.tc == tc {
		return m, settled.structured
	}
	out := proto.Clone(m).(*harnessv1.FromHarness)
	out.GetAgentEvent().Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: settled.tc}
	return out, settled.structured
}

// followReplyLocked notes ev's turn start, or a root agent's message text,
// for the turn's reply (IMM-2212). An agent the counter has seen started
// with a parent is a sub-agent; any other is a root agent, as for the
// summary's final answer. r.mu must be held, and r.counter must have
// counted ev's FromHarness already.
func (r *sessionRun) followReplyLocked(ev *harnessv1.AgentEvent) {
	if ts := ev.GetTurnStarted(); ts != nil {
		r.replies.started(ts.GetTurnId())
		return
	}
	if msg := ev.GetMessage(); msg != nil && !r.counter.subAgents[ev.GetAgentId()] {
		r.replies.message(msg.GetText())
	}
}

// followTurnLocked notes ev's turn id or completion on the message it
// answers, reporting true when the latest message's turn completed.
// structured is a completed turn's structured value (settleTurn). r.mu
// must be held.
func (r *sessionRun) followTurnLocked(ev *harnessv1.AgentEvent, now time.Time, structured json.RawMessage) bool {
	if ts := ev.GetTurnStarted(); ts != nil {
		if i := r.promptIndexLocked(ts.GetPromptId()); i >= 0 && r.prompts[i].turnID == "" && ts.GetTurnId() != "" {
			r.prompts[i].turnID = ts.GetTurnId()
			// From a harness that sends PromptConsumed, the turn of a
			// message the agent has not taken in can only be one that fails
			// it before it ran: its turn id is stored when it completes, so
			// one that stays queued (a stop) shows none.
			if !r.consumedCapable || !r.prompts[i].queued {
				r.ops = append(r.ops, sessionOp{start: &sqlc.StartSessionMessageParams{
					SessionID: r.id, Generation: r.gen, N: int32(r.prompts[i].n), TurnID: r.prompts[i].turnID,
				}})
			} else {
				r.prompts[i].startSkipped = true
			}
			// A turn that starts before the session decides to end is
			// one the agent is running, whatever PromptConsumed said: its
			// message is never kept queued to run again (keepsQueuedLocked).
			r.prompts[i].startedLive = !r.closing
		}
		if !r.consumedCapable {
			// A harness without PromptConsumed: the agent took the message
			// in when its turn started.
			r.consumeLocked(r.promptIndexLocked(ts.GetPromptId()), now)
		}
		r.startHarnessTurnLocked(ev, ts)
		return false
	}
	tc := ev.GetTurnCompleted()
	if tc == nil {
		return false
	}
	if r.interrupting != "" && tc.GetTurnId() == r.interrupting {
		// The turn a send now or a cancel asked to cut is over, cut or not
		// (IMM-2026, IMM-2452).
		r.interrupting, r.slotHandoff = "", true
	}
	// Every completion ends its turn's reply, a prompt's or not.
	reply := r.replies.completed(tc.GetTurnId())
	i := r.promptIndexLocked(tc.GetPromptId())
	if i < 0 && r.harnessTurn != "" && tc.GetTurnId() == r.harnessTurn {
		return r.endHarnessTurnLocked()
	}
	if i < 0 || r.prompts[i].done {
		return false
	}
	p := &r.prompts[i]
	if r.keepsQueuedLocked(tc) {
		// It never ran, so it has no turn.
		p.sent, p.turnID = false, ""
		return false
	}
	if r.consumedCapable && p.consumedAt.IsZero() && (tc.GetSuccess() || (r.closing && p.startedLive)) {
		// A belt for a harness that missed PromptConsumed (IMM-2209): a turn
		// that answered the message, or one it was running when the
		// session ended, took it in.
		r.consumeLocked(i, now)
		if p.startSkipped && p.turnID != "" {
			r.ops = append(r.ops, sessionOp{start: &sqlc.StartSessionMessageParams{
				SessionID: r.id, Generation: r.gen, N: int32(p.n), TurnID: p.turnID,
			}})
		}
	}
	p.done, p.ok, p.completedAt, p.queued = true, tc.GetSuccess(), now, false
	switch {
	case r.consumedCapable && p.consumedAt.IsZero():
		// Failed before the agent took it in: it never had a turn.
		p.turnID = ""
	case p.turnID == "":
		p.turnID = tc.GetTurnId()
	}
	// The turn is settled: an unstructured or failed one has no value, a
	// failure is only one Huddle accepts, and the error has no NUL
	// (settleStructuredTurn).
	if !p.ok {
		p.turnError = truncateRunes(r.scrub.text(tc.GetError()), maxTurnError)
		p.failure = failureName(tc.GetFailure())
	}
	p.structured = structured
	if p.ok {
		p.reply = r.replyText(reply)
	}
	r.ops = append(r.ops, sessionOp{complete: &sqlc.CompleteSessionMessageParams{
		SessionID: r.id, Generation: r.gen, N: int32(p.n), TurnID: p.turnID,
		CompletedAt:      pgtype.Timestamptz{Time: p.completedAt, Valid: true},
		Success:          pgtype.Bool{Bool: p.ok, Valid: true},
		Error:            p.turnError,
		Failure:          p.failure,
		StructuredOutput: p.structured,
		Reply:            p.reply,
	}})
	if r.turnOpenLocked() {
		// Another message is in the harness: its turn, or one the agent
		// has yet to take in. (None waits to be sent here: every message
		// accepted during a turn went at once on the slot it holds.)
		return false
	}
	if r.harnessTurn != "" {
		// A turn the harness started itself is still open: not idle.
		return false
	}
	if !r.closing && r.slotHandoff && r.nextUnsentLocked() >= 0 {
		// A send now cut the turn and a message still goes now: not idle.
		return false
	}
	r.inFlight = false
	if r.singleReply {
		// Its one turn is done (IMM-2222): stop as a user's stop does, so it
		// ends stopped. The turn_completed event (pending since record) and
		// the completion above are stored by the writer's last flush, which
		// runs before finish writes the final status, so a reader sees the
		// reply no later than the stop. No idle write: it never waits.
		r.requestStopLocked()
		return false
	}
	// idle while the harness waits for the next message. A session
	// already ending gets its final status from finish instead.
	if !r.closing {
		r.ops = append(r.ops, r.statusOpLocked(SessionIdle))
	}
	return true
}

// startHarnessTurnLocked marks the session running for a turn the
// harness started by itself (IMM-2639): one that answers no message of this
// run, begun while nothing was in flight. A prompted turn, or one begun
// while a message is in flight, already reads running. r.mu must be held.
func (r *sessionRun) startHarnessTurnLocked(ev *harnessv1.AgentEvent, ts *harnessv1.TurnStarted) {
	if r.promptIndexLocked(ts.GetPromptId()) >= 0 || ts.GetTurnId() == "" || r.counter.subAgents[ev.GetAgentId()] {
		return
	}
	if r.harnessTurn != "" {
		// The root agent began another turn: the one tracked can only have
		// ended without its completion reaching us, so the newest is the
		// one to wait for.
		r.harnessTurn = ts.GetTurnId()
		return
	}
	if r.inFlight || r.closing || r.singleReply {
		return
	}
	r.harnessTurn, r.inFlight = ts.GetTurnId(), true
	if !r.waitingSlot {
		r.ops = append(r.ops, r.statusOpLocked(SessionRunning))
	}
}

// endHarnessTurnLocked ends the turn startHarnessTurnLocked noted. The
// session goes idle unless a message was accepted meanwhile, whose own
// turn then decides. It reports true when it went idle. r.mu must be held.
func (r *sessionRun) endHarnessTurnLocked() bool {
	r.harnessTurn = ""
	for i := range r.prompts {
		if !r.prompts[i].done {
			return false
		}
	}
	r.inFlight = false
	if r.closing {
		return true
	}
	r.ops = append(r.ops, r.statusOpLocked(SessionIdle))
	return true
}

// keepsQueuedLocked reports whether tc fails a message the agent never
// took in because the harness was stopped other than by a person or an
// error (the deadline between turns, a server shutdown, a
// newer launch): the message stays queued, for the next launch to send
// (IMM-2209). r.mu must be held.
func (r *sessionRun) keepsQueuedLocked(tc *harnessv1.TurnCompleted) bool {
	if tc == nil || tc.GetSuccess() || !r.closing || r.userStopped || r.fatal {
		return false
	}
	i := r.promptIndexLocked(tc.GetPromptId())
	return i >= 0 && !r.prompts[i].done && r.prompts[i].queued && !r.prompts[i].startedLive
}

// consumeLocked notes that the agent took message i in, at now (IMM-2209):
// it is no longer queued, and its consumed_at is stored. Once only; i < 0
// is a prompt this launch did not send. r.mu must be held.
func (r *sessionRun) consumeLocked(i int, now time.Time) {
	if i < 0 || !r.prompts[i].consumedAt.IsZero() {
		return
	}
	p := &r.prompts[i]
	p.queued, p.consumedAt = false, now
	r.ops = append(r.ops, sessionOp{consume: &sqlc.ConsumeSessionMessageParams{
		SessionID: r.id, Generation: r.gen, N: int32(p.n),
		ConsumedAt: pgtype.Timestamptz{Time: now, Valid: true},
	}})
}

// isPrompt reports whether id is one of this run's messages.
func (r *sessionRun) isPrompt(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.promptIndexLocked(id) >= 0
}

func (r *sessionRun) promptIndexLocked(id string) int {
	if id == "" {
		return -1
	}
	for i := range r.prompts {
		if r.prompts[i].id == id {
			return i
		}
	}
	return -1
}

// fail notes one of the runner's own errors on the summary.
func (r *sessionRun) fail(msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counter.addError(r.scrub.text(msg))
	r.log.Warn("session error", zap.String("error", r.scrub.text(msg)))
}

// writer stores pending events and ops every flushEvery, or sooner when a
// batch is full, until stop closes; then it stores what is left.
func (r *sessionRun) writer(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	t := time.NewTicker(r.c.flushEvery)
	defer t.Stop()
	for {
		select {
		case <-t.C:
		case <-r.flushNow:
		case <-stop:
			r.flush()
			return
		}
		r.flush()
	}
}

// flush writes the pending events in one statement, then the queued message
// and status writes in order. A failed write is dropped and counted. A
// fenced write that stores nothing means the run has been superseded: it
// and everything after it are dropped, and the run stops its harness.
func (r *sessionRun) flush() {
	r.mu.Lock()
	batch, ops := r.pending, r.ops
	r.pending, r.ops = nil, nil
	r.mu.Unlock()
	if len(batch) == 0 && len(ops) == 0 {
		return
	}
	// Whatever this flush stored, the streams read the store again.
	defer r.c.broker.notify(r.idStr)
	// What this flush stored: a message or status write changes the lists' rows; events alone change only what
	// a row shows (IMM-2649).
	defer func(structure bool) {
		if structure {
			r.c.listing.notify(r.projectID)
		} else {
			r.c.listing.notifyEvents(r.projectID)
		}
	}(len(ops) > 0)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), labWriteTimeout)
	defer cancel()
	if r.isSuperseded() {
		return
	}
	if len(batch) > 0 {
		arg := sqlc.AppendSessionEventsParams{
			SessionID: r.id, Generation: r.gen,
			Seqs:        make([]int64, len(batch)),
			ReceivedAts: make([]pgtype.Timestamptz, len(batch)),
			Kinds:       make([]string, len(batch)),
			Events:      make([]string, len(batch)),
		}
		for i, e := range batch {
			arg.Seqs[i], arg.Kinds[i], arg.Events[i] = e.seq, e.kind, string(e.event)
			arg.ReceivedAts[i] = pgtype.Timestamptz{Time: e.receivedAt, Valid: true}
		}
		n, err := r.c.store.AppendSessionEvents(ctx, arg)
		switch {
		case err != nil:
			r.log.Warn("session: store events failed", zap.Int("events", len(batch)), zap.Error(err))
			r.mu.Lock()
			r.dropped += len(batch)
			r.mu.Unlock()
		case n == 0:
			r.supersede("events")
			return
		}
	}
	// Once a message is no longer queued its attachments are not needed again
	// (IMM-2220), so a batch that consumed or completed one deletes them.
	spent := false
	defer func() {
		if spent {
			r.deleteSpentAttachments(ctx)
		}
	}()
	for _, op := range ops {
		var (
			err  error
			n    int64
			kind string
		)
		if op.consume != nil || op.complete != nil {
			spent = true
		}
		switch {
		case op.insert != nil:
			kind = "message"
			if n, err = r.storeMessage(ctx, *op.insert); err == nil && n == 0 {
				r.supersede(kind)
				return
			}
		case op.start != nil:
			// No rows is a superseded run, a message whose insert was
			// dropped, or a turn id already stored: nothing to count.
			_, err = r.c.store.StartSessionMessage(ctx, *op.start)
		case op.priority != nil:
			// No rows: a superseded run, or a message no longer queued.
			_, err = r.c.store.SetSessionMessagePriority(ctx, *op.priority)
		case op.consume != nil:
			// No rows: as for start, or consumed_at already stored.
			_, err = r.c.store.ConsumeSessionMessage(ctx, *op.consume)
		case op.complete != nil:
			// No rows is either a superseded run or a message whose insert
			// was dropped, so it only counts as a dropped write.
			if n, err = r.c.store.CompleteSessionMessage(ctx, *op.complete); err == nil && n == 0 {
				err = errors.New("no stored message to complete")
			}
		case op.status != nil:
			kind = "status"
			if _, err = r.c.store.SetSessionStatus(ctx, *op.status); errors.Is(err, pgx.ErrNoRows) {
				r.supersede(kind)
				return
			}
		}
		if err != nil {
			r.log.Warn("session: store write failed", zap.Error(err))
			r.mu.Lock()
			r.droppedO++
			if op.insert != nil {
				// A message the API accepted, and may already have answered
				// for, is not stored: say which, not only how many writes
				// failed.
				r.log.Error("session: an accepted message was not stored", zap.Int32("n", op.insert.N), zap.Error(err))
				r.counter.addError(fmt.Sprintf("message %d was accepted but could not be stored: %s", op.insert.N, truncateRunes(r.scrub.text(err.Error()), maxStructuredReason)))
			}
			r.mu.Unlock()
		}
	}
}

// storeMessage inserts an accepted message. The backstop of its
// idempotency key (IMM-2218): an insert the key's unique index refuses
// means another message of the session already holds the key, which
// only a broken single-acceptor guarantee (IMM-2129) could cause. The
// message was accepted and may already be sent, so it is stored without
// the key rather than lost, and the conflict is logged as an error.
func (r *sessionRun) storeMessage(ctx context.Context, arg sqlc.InsertSessionMessageParams) (int64, error) {
	n, err := r.c.store.InsertSessionMessage(ctx, arg)
	if arg.IdempotencyKey.Valid && isKeyConflict(err) {
		r.log.Error("session: an accepted message's idempotency key is already stored on another message; stored without it",
			zap.Int32("n", arg.N))
		arg.IdempotencyKey, arg.RequestHash = pgtype.Text{}, nil
		n, err = r.c.store.InsertSessionMessage(ctx, arg)
	}
	return n, err
}

// isSuperseded reports whether a fenced write found a newer launch.
func (r *sessionRun) isSuperseded() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.superseded
}

// supersede notes that a fenced write (what) was refused: a newer launch
// owns the session, or it was deleted. The run stops its harness
// (drive) and writes nothing more.
func (r *sessionRun) supersede(what string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.superseded {
		return
	}
	r.superseded = true
	r.log.Warn("session: write refused; a newer launch owns the session, or it was deleted",
		zap.String("write", what), zap.Int64("generation", r.gen))
	close(r.supersededC)
}

// finish writes the final status and summary, fenced on the run's
// generation like every other write: a session already deleted, or
// claimed since by a newer launch (no row at this generation), is left
// alone. Messages the agent never took in (IMM-2209) are never sent when a
// person or an error ended the session, so they are unqueued; when it
// ended idle, between turns, the session is resumed to send them.
func (r *sessionRun) finish(status string) {
	r.mu.Lock()
	summary := r.summaryJSONLocked()
	superseded := r.superseded
	queued, untaken := r.queuedCountLocked() > 0, r.untakenCountLocked() > 0
	helloed := r.helloed
	r.mu.Unlock()
	if superseded {
		r.log.Info("session harness ended; superseded, so its final status is not written", zap.String("status", status))
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), labWriteTimeout)
	defer cancel()
	_, err := r.c.store.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{
		ID: r.id, Generation: r.gen, Status: status, Summary: summary,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		r.log.Info("session was deleted, or claimed by a newer launch; its final status is not written",
			zap.String("status", status), zap.Int64("generation", r.gen))
	case err != nil:
		r.log.Warn("session: final status write failed", zap.String("status", status), zap.Error(err))
	default:
		r.log.Info("session harness ended", zap.String("status", status))
	}
	if err != nil {
		return
	}
	// The count is of launches IN A ROW that never said Hello: any launch
	// that did resets it, and so does an ending that leaves nothing to
	// resume, so an entry lives only while retries are pending.
	if helloed || !sessionResumable(status) || !queued {
		r.c.forgetNoHello(r.idStr)
	}
	switch {
	case (status == SessionStopped || status == SessionFailed) && untaken:
		// The harness fails what it holds as it stops; a message it never
		// answered for is unqueued here.
		if _, err := r.c.store.UnqueueSessionMessages(ctx, sqlc.UnqueueSessionMessagesParams{
			SessionID: r.id, Generation: r.gen,
		}); err != nil {
			r.log.Warn("session: unqueue messages failed", zap.Error(err))
		}
		r.deleteSpentAttachments(ctx)
	case sessionResumable(status) && queued:
		// A launch that never said Hello is retried after a backoff, as a
		// refusal for now is, but only maxNoHelloResumes times in a row:
		// past that the next message, or the next server start, resumes it.
		if helloed {
			r.log.Info("session ended with queued messages; resuming it to send them")
			r.c.resumeLater(r.idStr, r.finished, 0)
			return
		}
		switch n := r.c.noteNoHello(r.idStr); {
		case n <= maxNoHelloResumes:
			r.log.Warn("session harness ended before Hello with queued messages; retrying after a backoff", zap.Int("attempt", n))
			r.c.resumeLater(r.idStr, r.finished, n)
		default:
			r.log.Warn("session harness keeps ending before Hello; its queued messages wait for the next message or server start", zap.Int("attempts", n-1))
		}
	}
}

// summaryJSONLocked is the summary as of now, scrubbed JSON. r.mu must be
// held.
func (r *sessionRun) summaryJSONLocked() []byte {
	now := r.c.now()
	s := r.counter.summary()
	s.Events = r.seq - r.seqBase
	s.TotalTimeMS = now.Sub(r.started).Milliseconds()
	s.Prompts = len(r.prompts)
	s.EndReason = r.endReason
	if r.keepReason != "" && s.EndReason == "" && !r.helloed {
		// A relaunch that kept the mode across a rollout (IMM-2635) or a
		// restart (IMM-2641) and whose harness never said Hello leaves the
		// session as it was: the retry must still know why, or it
		// would reset to Ask.
		s.EndReason = r.keepReason
	}
	// The time from each sent message to its turn completing, counted once
	// where messages overlap: one folded into a running turn (IMM-2209)
	// adds only what it extends the turn by.
	var covered time.Time
	for _, p := range r.prompts {
		if !p.sent && !p.done {
			// Not sent yet, so no time on it.
			continue
		}
		end := now
		if p.done {
			end = p.completedAt
		}
		// A message a resume adopted was accepted by an earlier launch;
		// this launch's time on it starts with the launch.
		start := p.sentAt
		if start.Before(r.started) {
			start = r.started
		}
		if start.Before(covered) {
			start = covered
		}
		if end.After(start) {
			s.WallTimeMS += end.Sub(start).Milliseconds()
			covered = end
		}
	}
	if r.prior != nil {
		mergePriorSummary(s, *r.prior)
	}
	for _, d := range []struct {
		n    int
		what string
	}{{r.dropped, "events"}, {r.droppedO, "message or status writes"}} {
		if d.n > 0 {
			s.ErrorCount++
			if len(s.Errors) < maxLabErrors {
				s.Errors = append(s.Errors, fmt.Sprintf("%d %s could not be stored", d.n, d.what))
			}
		}
	}
	enc, err := json.Marshal(s)
	if err != nil {
		return nil
	}
	return r.scrub.json(enc)
}

// mergePriorSummary adds a resumed session's stored summary to this
// launch's counts in s: the counts and times are summed, the stored errors
// come first, and the final answer is this launch's once it has one. The end
// reason is this launch's own.
func mergePriorSummary(s *LabRunSummary, prior LabRunSummary) {
	s.WallTimeMS += prior.WallTimeMS
	s.TotalTimeMS += prior.TotalTimeMS
	s.Prompts += prior.Prompts
	s.Turns += prior.Turns
	s.ToolCalls += prior.ToolCalls
	s.SubAgents += prior.SubAgents
	s.Events += prior.Events
	s.ErrorCount += prior.ErrorCount
	errs := append([]string{}, prior.Errors...)
	for _, e := range s.Errors {
		if len(errs) >= maxLabErrors {
			break
		}
		errs = append(errs, e)
	}
	if len(errs) > maxLabErrors {
		errs = errs[:maxLabErrors]
	}
	s.Errors = errs
	if s.FinalAnswer == "" {
		s.FinalAnswer = prior.FinalAnswer
	}
}

// launchInline is inlineSupport for a launch: the stored answer only, read
// with its own bound, since a launch has no request to cancel it.
func (c *sessionRunner) launchInline(p labPlan) inlineSupport {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.inlineSupport(ctx, p, false)
}

// inlineSupport is whether p's model takes images and PDFs as content
// blocks (ProviderAPI.InlineSupport): with detect it asks the provider for
// a model nothing is stored for, without it reads what is stored. With no
// capability source it is the provider's inline_attachments override.
func (c *sessionRunner) inlineSupport(ctx context.Context, p labPlan, detect bool) inlineSupport {
	if p.subscription != "" {
		// Claude takes images and PDFs; there is no provider to probe.
		return inlineSupport{images: true, pdfs: true}
	}
	if c.caps == nil {
		return inlineFrom(unknownCaps, p.provider.InlineAttachments)
	}
	return c.caps.InlineSupport(ctx, p.provider, p.secret, p.cfg.Model, detect)
}

// noteCapabilityError records "no images" for (provider, model) when m is a
// provider error whose text says the model cannot take an image (IMM-2719,
// isImageCapabilityText), so the next image sent to that model goes as a
// file. It is the server's own receipt of the event, not the UI. The store
// write runs off the caller's path, bounded; a failure is only logged.
func (c *sessionRunner) noteCapabilityError(provider pgtype.UUID, model string, m *harnessv1.FromHarness) {
	pe := m.GetAgentEvent().GetProviderError()
	if c.caps == nil || pe == nil || !isImageCapabilityText(pe.GetMessage()) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.caps.MarkModelNoImages(ctx, provider, model); err != nil {
			c.log.Warn("cannot record that a model takes no images", zap.String("provider_id", uuidString(provider)), zap.Error(err))
		}
	}()
}

// repoWorkspaceFor is w with the check that the session still exists, which the
// driver asks after making the session's claim (IMM-3041). A store that cannot
// look a session up (a fake) asks nothing.
func (c *sessionRunner) repoWorkspaceFor(w *runtime.RepoWorkspace, id pgtype.UUID) *runtime.RepoWorkspace {
	if w == nil {
		return nil
	}
	out := *w
	if g, ok := c.store.(interface {
		GetSession(ctx context.Context, id pgtype.UUID) (sqlc.Session, error)
	}); ok {
		out.StillWanted = func(ctx context.Context) bool {
			_, err := g.GetSession(ctx, id)
			return !errors.Is(err, pgx.ErrNoRows)
		}
	}
	return &out
}
