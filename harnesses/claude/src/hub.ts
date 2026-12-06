import { create } from '@bufbuild/protobuf';
import { timestampNow } from '@bufbuild/protobuf/wkt';
import { createClient, type Transport } from '@connectrpc/connect';
import { createGrpcTransport } from '@connectrpc/connect-node';
import {
  CapabilitiesSchema,
  FromHarnessSchema,
  HeartbeatSchema,
  HelloSchema,
  HarnessHub,
  type AgentEvent,
  DispatchCancelSchema,
  DispatchDetachSchema,
  McpCancelSchema,
  type McpCallTool,
  type McpCallToolResult,
  type SkillBundle,
  type SkillFetch,
  type SkillsLoaded,
  type LoginCode,
  type LoginResult,
  LoginUrlSchema,
  type McpListTools,
  type McpListToolsResult,
  type AgentsResult,
  type Attached,
  type DispatchRequested,
  type DispatchResult,
  type FromHarness,
  type PermissionDecision,
  type BranchReport,
  type GoalOutcome,
  type GoalProposal,
  type SessionGoal,
  type WorktreeReport,
  type RepoCloneReport,
  type InterruptTurn,
  type CompactContext,
  type McpServers,
  type SessionContext,
  type PermissionRules,
  type QuestionAnswer,
  type Prompt,
  type Snapshot,
  type SnapshotRequest,
} from './gen/huddle/harness/v1/harness_pb.js';
import { INLINE_MEDIA_TYPES } from './runner.js';
import type { AgentsRequest } from './agents.js';

export interface HubOptions {
  addr: string;
  token: string;
  launchId: string;
  harnessId: string;
  harnessVersion: string;
  hookNames: string[];
  /** The tool names the runner allows, reported as Capabilities.allowed_tools. */
  allowedTools: string[];
  onPrompt: (p: Prompt) => void;
  onSnapshotRequest: (r: SnapshotRequest) => Snapshot; // reply is sent by the client
  /** The hub's answer to a held tool call (IMM-2063); the runner resolves it. */
  onPermissionDecision?: (d: PermissionDecision) => void;
  /**
   * Hello's Capabilities.permission_requests: the runner holds calls for a
   * decision (askPermission). Default false; the Go hub refuses to send a
   * decision to a harness that did not advertise it.
   */
  permissionRequests?: boolean;
  /** The hub's answer to a held question (IMM-2015); the runner resolves it. */
  onQuestionAnswer?: (a: QuestionAnswer) => void;
  /** The hub's request to interrupt a turn (IMM-2026); the runner ignores one for a turn not running. */
  onInterruptTurn?: (i: InterruptTurn) => void;
  /** The hub's request to compact the context now (IMM-2455); the runner answers with Compaction events. */
  onCompactContext?: (c: CompactContext) => void;
  /**
   * Hello's Capabilities.compact_context: the runner honours CompactContext
   * (IMM-2455). Default false; Huddle never sends one to a harness that does
   * not say true.
   */
  compactContext?: boolean;
  /**
   * The project's whole always-allow list (IMM-2417); it replaces the one
   * before. Called only after Hello's project_permission_rules.
   */
  onPermissionRules?: (r: PermissionRules) => void;
  /**
   * Hello's Capabilities.project_permission_rules: the runner applies
   * PermissionRules. Default false; Huddle offers Always allow only for a
   * harness that says true.
   */
  projectPermissionRules?: boolean;
  /** The session's whole MCP server list (IMM-2773); it replaces the one before. Called only after Hello's live_mcp_servers. */
  onMcpServers?: (m: McpServers) => void;
  /** Hello's Capabilities.live_mcp_servers: the runner applies McpServers to the running query. Default false; Huddle sends none otherwise. */
  liveMcpServers?: boolean;
  /** The whole re-rendered session.md (IMM-2776); it replaces the file before. Called only after Hello's live_session_context. */
  onSessionContext?: (c: SessionContext) => void;
  /** Hello's Capabilities.live_session_context: the harness rewrites its session.md on SessionContext. Default false; Huddle sends none otherwise. */
  liveSessionContext?: boolean;
  /** Hello's Capabilities.session_goal: the harness holds the agent to the session's goal (IMM-3058). Default false; Huddle sends no SessionGoal otherwise. */
  sessionGoal?: boolean;
  /** Called with each SessionGoal push (IMM-3058). */
  onSessionGoal?: (g: SessionGoal) => void;
  /**
   * Hello's Capabilities.question_requests: the runner holds the agent's
   * questions for an answer. Default false; the Go hub refuses to send an
   * answer to a harness that did not advertise it.
   */
  questionRequests?: boolean;
  /**
   * Hello's Capabilities.unattended: the runner runs this session
   * unattended (IMM-2217). Default false; Huddle stops an unattended
   * session whose harness does not say so.
   */
  unattended?: boolean;
  /**
   * The server's answer to a dispatch_agent request (IMM-2655); the dispatch
   * broker settles the pending call. An unknown request id is dropped there.
   */
  onDispatchResult?: (r: DispatchResult) => void;
  /** The server's answer to a list_agents, read_agent or stop_agent request (IMM-3097). */
  onAgentsResult?: (r: AgentsResult) => void;
  /**
   * Called each time the hub accepts a stream (its Attached), on the first and
   * on every reconnect. The dispatch broker resends the detaches the server has
   * not answered (IMM-3096).
   */
  onAttached?: (attached: Attached) => void;
  /** The server's answers to MCP proxy requests (IMM-2676); the MCP broker settles the pending calls. */
  onMcpListToolsResult?: (r: McpListToolsResult) => void;
  onMcpCallToolResult?: (r: McpCallToolResult) => void;
  /** The server's answer to a SkillFetch (IMM-2879); the skills broker settles the pending fetch. */
  onSkillBundle?: (r: SkillBundle) => void;
  /** The code#state relayed to a login launch (IMM-2961); never logged. */
  onLoginCode?: (c: LoginCode) => void;
  heartbeatMs?: number; // default 3000
  backoffStartMs?: number; // default 500, doubles each failure, max backoffMaxMs
  backoffMaxMs?: number; // default 5000
  giveUpMs?: number; // default 60000 with no connection
  transport?: Transport; // tests may inject; default createGrpcTransport({ baseUrl: `http://${addr}` })
}

interface HubResolvedOptions {
  addr: string;
  token: string;
  launchId: string;
  harnessId: string;
  harnessVersion: string;
  hookNames: string[];
  allowedTools: string[];
  onPrompt: (p: Prompt) => void;
  onSnapshotRequest: (r: SnapshotRequest) => Snapshot;
  onPermissionDecision?: (d: PermissionDecision) => void;
  permissionRequests: boolean;
  onQuestionAnswer?: (a: QuestionAnswer) => void;
  onInterruptTurn?: (i: InterruptTurn) => void;
  onCompactContext?: (c: CompactContext) => void;
  compactContext: boolean;
  onPermissionRules?: (r: PermissionRules) => void;
  projectPermissionRules: boolean;
  onMcpServers?: (m: McpServers) => void;
  liveMcpServers: boolean;
  onSessionContext?: (c: SessionContext) => void;
  liveSessionContext: boolean;
  sessionGoal: boolean;
  onSessionGoal?: (g: SessionGoal) => void;
  questionRequests: boolean;
  unattended: boolean;
  onDispatchResult?: (r: DispatchResult) => void;
  onAgentsResult?: (r: AgentsResult) => void;
  onAttached?: (attached: Attached) => void;
  onMcpListToolsResult?: (r: McpListToolsResult) => void;
  onMcpCallToolResult?: (r: McpCallToolResult) => void;
  onSkillBundle?: (r: SkillBundle) => void;
  onLoginCode?: (c: LoginCode) => void;
  heartbeatMs: number;
  backoffStartMs: number;
  backoffMaxMs: number;
  giveUpMs: number;
}

const SENTINEL: unique symbol = Symbol('hub channel closed');

// A promise-based queue: push resolves one pending next(), or queues.
// When closed, next() yields SENTINEL and push is a no-op (returns false).
class Channel {
  private queue: FromHarness[] = [];
  private waiters: Array<(v: FromHarness | typeof SENTINEL) => void> = [];
  private isClosed = false;

  push(value: FromHarness): boolean {
    if (this.isClosed) return false;
    const waiter = this.waiters.shift();
    if (waiter) {
      waiter(value);
    } else {
      this.queue.push(value);
    }
    return true;
  }

  next(): Promise<FromHarness | typeof SENTINEL> {
    const queued = this.queue.shift();
    if (queued !== undefined) return Promise.resolve(queued);
    if (this.isClosed) return Promise.resolve(SENTINEL);
    return new Promise((resolve) => this.waiters.push(resolve));
  }

  // Takes the frames pushed but not yet pulled, when the attempt ends.
  drain(): FromHarness[] {
    const rest = this.queue;
    this.queue = [];
    return rest;
  }

  close(): void {
    this.isClosed = true;
    for (const waiter of this.waiters.splice(0)) waiter(SENTINEL);
  }
}

// close() first half-closes the stream so queued frames can flush; if the
// stream has not ended after this long, it is aborted.
const CLOSE_GRACE_MS = 2000;

export class HubClient {
  private readonly opts: HubResolvedOptions;
  private readonly transport: Transport;
  // Events not yet handed to a stream, oldest first. An attempt takes them
  // one at a time as the transport pulls, so an attempt that fails leaves
  // the rest here for the next one.
  private pending: FromHarness[] = [];
  // The live channel of the in-flight attempt, if any.
  private activeChannel: Channel | undefined;
  private activeAbort: AbortController | undefined;
  private closeTimer: ReturnType<typeof setTimeout> | undefined;
  private wake: (() => void) | undefined;
  // Set once the current attempt has proved live by receiving a message
  // from the hub. The hub acks every stream it accepts with Attached, so a
  // live stream is always seen through that, quiet or not. Nothing weaker
  // counts: the transport pulls outgoing frames before the server has
  // answered, response headers also arrive on an immediate refusal, and a
  // timer firing proves only that time passed, so an event-loop stall would
  // let it fire before a refusal already on the way is read.
  private attemptLive = false;
  private isClosed = false;
  private runPromise: Promise<void> | undefined;

  constructor(opts: HubOptions) {
    this.opts = {
      addr: opts.addr,
      token: opts.token,
      launchId: opts.launchId,
      harnessId: opts.harnessId,
      harnessVersion: opts.harnessVersion,
      hookNames: opts.hookNames,
      allowedTools: opts.allowedTools,
      onPrompt: opts.onPrompt,
      onSnapshotRequest: opts.onSnapshotRequest,
      onPermissionDecision: opts.onPermissionDecision,
      permissionRequests: opts.permissionRequests ?? false,
      onQuestionAnswer: opts.onQuestionAnswer,
      onInterruptTurn: opts.onInterruptTurn,
      onCompactContext: opts.onCompactContext,
      compactContext: opts.compactContext ?? false,
      onPermissionRules: opts.onPermissionRules,
      projectPermissionRules: opts.projectPermissionRules ?? false,
      onMcpServers: opts.onMcpServers,
      liveMcpServers: opts.liveMcpServers ?? false,
      onSessionContext: opts.onSessionContext,
      liveSessionContext: opts.liveSessionContext ?? false,
      sessionGoal: opts.sessionGoal ?? false,
      onSessionGoal: opts.onSessionGoal,
      questionRequests: opts.questionRequests ?? false,
      unattended: opts.unattended ?? false,
      onDispatchResult: opts.onDispatchResult,
      onAgentsResult: opts.onAgentsResult,
      onAttached: opts.onAttached,
      onMcpListToolsResult: opts.onMcpListToolsResult,
      onMcpCallToolResult: opts.onMcpCallToolResult,
      onSkillBundle: opts.onSkillBundle,
      onLoginCode: opts.onLoginCode,
      heartbeatMs: opts.heartbeatMs ?? 3000,
      backoffStartMs: opts.backoffStartMs ?? 500,
      backoffMaxMs: opts.backoffMaxMs ?? 5000,
      giveUpMs: opts.giveUpMs ?? 60000,
    };
    this.transport = opts.transport ?? createGrpcTransport({ baseUrl: `http://${opts.addr}` });
  }

  run(): Promise<void> {
    if (!this.runPromise) this.runPromise = this.runLoop();
    return this.runPromise;
  }

  send(ev: AgentEvent): void {
    const frame = this.wrapEvent(ev);
    const channel = this.activeChannel;
    if (channel && channel.push(frame)) return;
    this.pending.push(frame);
  }

  /**
   * Send a dispatch_agent request (IMM-2655) on the live stream, and say
   * whether it went out. It is not queued for a later stream (a stale
   * request would start a child nobody asked for any more), so a caller that
   * gets false fails its tool call. Once sent, a request survives a stream
   * ending: the server's wait outlives a reconnect and answers on the
   * current stream, so the pending call is kept, not failed.
   */
  sendDispatch(req: DispatchRequested): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'dispatchRequested', value: req } }));
  }

  /**
   * Withdraw a dispatch_agent request (IMM-2659): the server stops the child
   * it started. Best effort, false when there is no live stream; a lost
   * cancel is not retried (the child still ends with its parent's stop).
   */
  sendDispatchCancel(requestId: string): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'dispatchCancel', value: create(DispatchCancelSchema, { requestId }) } }));
  }

  /**
   * Send a list_agents, read_agent or stop_agent request (IMM-3097) on the live
   * stream, and say whether it went out. Not queued for a later stream, like
   * sendDispatch: a stale stop must not run after its call has failed.
   */
  sendAgents(req: AgentsRequest): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: req }));
  }

  /**
   * Leave a dispatch_agent request's child running (IMM-3096): the turn that
   * waited for it was interrupted, and the server treats the child as a
   * background child from now on. Best effort, false when there is no live
   * stream.
   */
  sendDispatchDetach(requestId: string): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'dispatchDetach', value: create(DispatchDetachSchema, { requestId }) } }));
  }

  /**
   * Send an MCP proxy request (IMM-2676) on the live stream, and say whether
   * it went out. Like sendDispatch it is not queued for a later stream: a
   * caller that gets false fails its tool call. Once sent, a request
   * survives a stream ending, because the server answers on the current one.
   */
  sendMcpListTools(req: McpListTools): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'mcpListTools', value: req } }));
  }

  sendMcpCallTool(req: McpCallTool): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'mcpCallTool', value: req } }));
  }

  /**
   * Ask the server for one skill's bundle (IMM-2879) on the live stream, and
   * say whether it went out. Not queued for a later stream, like the MCP
   * requests: the skills broker retries while there is none.
   */
  sendSkillFetch(req: SkillFetch): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'skillFetch', value: req } }));
  }

  /** Tell the server which skills were placed and which skipped (IMM-2879). Best effort: false when there is no live stream. */
  sendSkillsLoaded(report: SkillsLoaded): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'skillsLoaded', value: report } }));
  }

  /** Send a login launch's authorize URL (IMM-2961). False when there is no live stream; the caller retries. */
  sendLoginUrl(url: string): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'loginUrl', value: create(LoginUrlSchema, { url }) } }));
  }

  /** Send how a login launch ended (IMM-2961), once, just before close. False when there is no live stream. */
  sendLoginResult(result: LoginResult): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'loginResult', value: result } }));
  }

  /** Withdraw an MCP request: the server stops the remote call and sends no answer. Best effort. */
  sendMcpCancel(requestId: string): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'mcpCancel', value: create(McpCancelSchema, { requestId }) } }));
  }

  /**
   * Tell the server what became of this child's git worktree (IMM-2656).
   * Best effort: false when there is no live stream.
   */
  sendWorktreeReport(report: WorktreeReport): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'worktreeReport', value: report } }));
  }

  /** Tell the server what became of one linked repository's clone (IMM-3041). Best effort. */
  sendRepoCloneReport(report: RepoCloneReport): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'repoCloneReport', value: report } }));
  }

  /** Send the owner a goal the agent proposes (IMM-3060). Best effort: false when there is no live stream. */
  sendGoalProposal(proposal: GoalProposal): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'goalProposal', value: proposal } }));
  }

  /** Tell the server how the agent ended its work on the goal (IMM-3058). Best effort: false when there is no live stream. */
  sendGoalOutcome(outcome: GoalOutcome): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'goalOutcome', value: outcome } }));
  }

  /**
   * Tell the server the git branch the session works on (IMM-2952). Best
   * effort: false when there is no live stream, so the caller tries again.
   */
  sendBranchReport(report: BranchReport): boolean {
    const channel = this.activeChannel;
    if (!channel || this.isClosed) return false;
    return channel.push(create(FromHarnessSchema, { msg: { case: 'branchReport', value: report } }));
  }

  close(): void {
    if (this.isClosed) return;
    this.isClosed = true;
    this.activeChannel?.close();
    this.wake?.();
    const abort = this.activeAbort;
    if (abort) {
      this.closeTimer = setTimeout(() => abort.abort(), CLOSE_GRACE_MS);
      this.closeTimer.unref?.();
    }
  }

  private wrapEvent(ev: AgentEvent): FromHarness {
    return create(FromHarnessSchema, { msg: { case: 'agentEvent', value: ev } });
  }

  private hello(): FromHarness {
    return create(FromHarnessSchema, {
      msg: {
        case: 'hello',
        value: create(HelloSchema, {
          harnessId: this.opts.harnessId,
          harnessKind: 'claude-agent-sdk',
          harnessVersion: this.opts.harnessVersion,
          capabilities: create(CapabilitiesSchema, {
            subagentTools: true,
            subagentState: true,
            exactParentLinks: true,
            agentModel: true,
            agentProvider: true,
            permissionRequests: this.opts.permissionRequests,
            questionRequests: this.opts.questionRequests,
            unattended: this.opts.unattended,
            projectPermissionRules: this.opts.projectPermissionRules,
            liveMcpServers: this.opts.liveMcpServers,
            liveSessionContext: this.opts.liveSessionContext,
            // IMM-3052: main.ts clones HUDDLE_REPO_CLONES before the first
            // turn, so Huddle does not tell the session its repositories
            // were left out.
            repoClones: true,
            sessionGoal: this.opts.sessionGoal,
            // IMM-2636: stream_event message_start (the runner sets
            // includePartialMessages), see Mapper.streamEvent.
            modelCallActivity: true,
            // IMM-2058: PreCompact/PostCompact, CwdChanged (and system/init's
            // cwd) and TaskCreated/TaskCompleted are mapped; worktrees are
            // not, because registering WorktreeCreate replaces the SDK's own
            // worktree creation.
            compactionEvents: true,
            cwdEvents: true,
            worktreeEvents: false,
            taskEvents: true,
            // IMM-2064: system/task_progress maps to Progress on the
            // sub-agent that owns the task.
            progressEvents: true,
            // IMM-2065: result.usage and result.modelUsage map to Usage.
            usageEvents: true,
            // The SDK reports usage per model, not per agent: every Usage
            // goes on the main agent and includes its sub-agents.
            usagePerAgent: false,
            // IMM-2013: thinking blocks in assistant messages map to Thought.
            thoughtEvents: true,
            // IMM-2192: Prompt.output_schema runs the turn with the SDK's
            // structured output (Options.outputFormat), and its
            // TurnCompleted carries result.structured_output.
            structuredOutput: true,
            // IMM-2209: the CLI's --replay-user-messages echo maps to
            // PromptConsumed, once per prompt it takes in.
            promptConsumed: true,
            // IMM-2221: Prompt.fresh runs the turn in a query of its own,
            // under a new session id, with none of the earlier turns.
            freshTurns: true,
            // IMM-2219: Prompt.temperature runs the turn in a query whose
            // CLI sends it on the turn's main calls (runner.ts, EXTRA_BODY_ENV).
            temperature: true,
            // IMM-2026: InterruptTurn cuts the running turn short with
            // Query.interrupt(); the session stays up.
            interruptTurn: true,
            // IMM-3103: an omitted dispatch_agent background goes out unset
            // and the server decides; only a server told this reads unset so.
            dispatchBackgroundDefault: true,
            // IMM-2455: CompactContext sends the CLI /compact (runner.ts,
            // COMPACT_COMMAND), which an unattended session cannot run; and
            // after each turn and compaction the runner reads
            // Query.getContextUsage into ContextUsage.
            compactContext: this.opts.compactContext,
            contextUsageEvents: true,
            // IMM-2220: an inline attachment of one of these types goes to
            // the model as a content block, any other is written as a file
            // into the working directory, and a prompt with attachments
            // runs as a turn of its own.
            inlineMediaTypes: [...INLINE_MEDIA_TYPES],
            attachmentFiles: true,
            hookNames: this.opts.hookNames,
            allowedTools: this.opts.allowedTools,
          }),
        }),
      },
    });
  }

  private heartbeat(): FromHarness {
    return create(FromHarnessSchema, {
      msg: { case: 'heartbeat', value: create(HeartbeatSchema, { sentAt: timestampNow() }) },
    });
  }

  // Waits ms, or less if close() is called meanwhile.
  private sleep(ms: number): Promise<void> {
    return new Promise<void>((resolve) => {
      const timer = setTimeout(done, ms);
      const self = this;
      function done() {
        clearTimeout(timer);
        self.wake = undefined;
        resolve();
      }
      this.wake = done;
    });
  }

  private async runLoop(): Promise<void> {
    let backoff = this.opts.backoffStartMs;
    // When the client last had a live stream (or started); give up once it
    // has been without one for giveUpMs.
    let disconnectedSince = Date.now();
    while (!this.isClosed) {
      this.attemptLive = false;
      try {
        await this.attempt();
      } catch {
        // stream or connection error; retry after the backoff
      }
      if (this.attemptLive) {
        backoff = this.opts.backoffStartMs;
        disconnectedSince = Date.now();
      }
      if (this.isClosed) break;
      if (Date.now() - disconnectedSince >= this.opts.giveUpMs) {
        throw new Error(`hub: no connection for ${this.opts.giveUpMs}ms`);
      }
      await this.sleep(backoff);
      backoff = Math.min(backoff * 2, this.opts.backoffMaxMs);
    }
  }

  // One attach attempt: Hello, then the pending events in order, then live
  // events, heartbeats and snapshot replies. The hub's first message,
  // Attached, gives the last seq it has applied per agent: events at or
  // below it are dropped, and the rest are resent, in order, if this stream
  // ends before the hub has them. Ends when the stream ends; throws on a
  // stream error.
  private async attempt(): Promise<void> {
    const self = this;
    const channel = new Channel();
    const abort = new AbortController();
    this.activeChannel = channel;
    this.activeAbort = abort;
    // Events handed to this attempt's transport, in order.
    let inflight: FromHarness[] = [];
    // Per agent, the last seq this stream's Attached said the hub applied.
    const applied = new Map<string, bigint>();
    const unconfirmed = (f: FromHarness): boolean => {
      if (f.msg.case !== 'agentEvent') return false;
      const seq = applied.get(f.msg.value.agentId);
      return seq === undefined || f.msg.value.seq > seq;
    };

    const outgoing = (async function* (): AsyncGenerator<FromHarness> {
      yield self.hello();
      // Shift only as the transport pulls, so an unsent event stays queued.
      while (self.pending.length > 0) {
        const frame = self.pending.shift() as FromHarness;
        inflight.push(frame);
        yield frame;
      }
      while (true) {
        const next = await channel.next();
        if (next === SENTINEL) return;
        if (next.msg.case === 'agentEvent') inflight.push(next);
        yield next;
      }
    })();

    const heartbeat = setInterval(() => channel.push(this.heartbeat()), this.opts.heartbeatMs);

    try {
      const client = createClient(HarnessHub, this.transport);
      const incoming = client.attach(outgoing, {
        signal: abort.signal,
        headers: {
          authorization: `Bearer ${this.opts.token}`,
          'huddle-launch-id': this.opts.launchId,
        },
      });
      for await (const m of incoming) {
        this.attemptLive = true;
        if (m.msg.case === 'attached') {
          // Drop what the hub already has, sent on this stream or still
          // queued for it. What is left keeps its order: the queued events
          // go out next, before newer ones, and the inflight ones are
          // resent if this stream ends.
          for (const [agentId, seq] of Object.entries(m.msg.value.appliedSeq)) applied.set(agentId, seq);
          inflight = inflight.filter(unconfirmed);
          this.pending = this.pending.filter(unconfirmed);
          try {
            this.opts.onAttached?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
          continue;
        }
        if (m.msg.case === 'prompt') {
          try {
            this.opts.onPrompt(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        } else if (m.msg.case === 'snapshotRequest') {
          let snapshot: Snapshot | undefined;
          try {
            snapshot = this.opts.onSnapshotRequest(m.msg.value);
          } catch {
            snapshot = undefined;
          }
          if (snapshot) {
            channel.push(create(FromHarnessSchema, { msg: { case: 'snapshot', value: snapshot } }));
          }
        } else if (m.msg.case === 'permissionDecision') {
          // The hub's answer to a held tool call (IMM-2063); the runner settles
          // the matching pending permission. A callback error must not end the
          // stream, and an unknown request id is dropped by the runner.
          try {
            this.opts.onPermissionDecision?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        } else if (m.msg.case === 'permissionRules') {
          // The project's always-allow list (IMM-2417), a full replacement.
          // A callback error must not end the stream.
          try {
            this.opts.onPermissionRules?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        } else if (m.msg.case === 'mcpServers') {
          // The session's MCP servers (IMM-2773), a full replacement. A
          // callback error must not end the stream.
          try {
            this.opts.onMcpServers?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        } else if (m.msg.case === 'sessionContext') {
          // The whole session.md (IMM-2776). A callback error must not end
          // the stream.
          try {
            this.opts.onSessionContext?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        } else if (m.msg.case === 'sessionGoal') {
          // The session's goal, or that it is cleared (IMM-3058). A callback
          // error must not end the stream.
          try {
            this.opts.onSessionGoal?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        } else if (m.msg.case === 'interruptTurn') {
          // The hub's request to cut a turn short (IMM-2026). A callback
          // error must not end the stream.
          try {
            this.opts.onInterruptTurn?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        } else if (m.msg.case === 'compactContext') {
          // The hub's request to compact the context (IMM-2455). A callback
          // error must not end the stream.
          try {
            this.opts.onCompactContext?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        } else if (m.msg.case === 'dispatchResult') {
          // The server's answer to a dispatch_agent request (IMM-2655). A
          // callback error must not end the stream.
          try {
            this.opts.onDispatchResult?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        } else if (m.msg.case === 'agentsResult') {
          // The server's answer to a list_agents, read_agent or stop_agent
          // request (IMM-3097). A callback error must not end the stream.
          try {
            this.opts.onAgentsResult?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        } else if (m.msg.case === 'mcpListToolsResult') {
          // The server's answer to an MCP tools/list request (IMM-2676). A
          // callback error must not end the stream.
          try {
            this.opts.onMcpListToolsResult?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        } else if (m.msg.case === 'mcpCallToolResult') {
          try {
            this.opts.onMcpCallToolResult?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        } else if (m.msg.case === 'skillBundle') {
          // The server's answer to a skill fetch (IMM-2879).
          try {
            this.opts.onSkillBundle?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        } else if (m.msg.case === 'loginCode') {
          // The code#state for a login launch (IMM-2961). Never logged.
          try {
            this.opts.onLoginCode?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        } else if (m.msg.case === 'questionAnswer') {
          // The hub's answer to a held question (IMM-2015), straight to the
          // runner's pending question, never through the prompt stream.
          try {
            this.opts.onQuestionAnswer?.(m.msg.value);
          } catch {
            // a callback error must not end the stream
          }
        }
      }
    } finally {
      clearInterval(heartbeat);
      clearTimeout(this.closeTimer);
      this.closeTimer = undefined;
      this.activeChannel = undefined;
      this.activeAbort = undefined;
      // Requeue every event the hub has not confirmed, oldest first: those
      // the transport took (they may never have reached the hub), then those
      // still pending, then those pushed to this attempt but never pulled.
      // The hub drops a seq it has already applied, so a resend cannot apply
      // twice. Heartbeats and snapshot replies belong to this stream and are
      // dropped: the hub asks for a fresh snapshot after the next Hello.
      const unpulled = channel.drain();
      channel.close();
      const notTaken = this.pending.splice(0);
      // Finish the generator before reading inflight: a frame it was
      // already handing over when the stream failed is recorded by then.
      await outgoing.return(undefined).catch(() => {});
      // send() queues on pending once the channel is gone, so anything there
      // now arrived during the await and is the newest.
      const late = this.pending.splice(0);
      this.pending = [...inflight, ...notTaken, ...unpulled, ...late].filter(unconfirmed);
    }
  }
}
