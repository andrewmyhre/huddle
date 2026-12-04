// The mapper between the Claude Agent SDK and the huddle-go harness contract.
//
// The SDK speaks a JSON stream of system, assistant, user and result messages
// plus hook callbacks. The contract speaks AgentEvent: one stream per agent,
// each numbered from 1 with a monotonically increasing seq. Mapper is the
// state machine that turns one into the other.
//
// It is driven from the harness (which owns the transport), never from the
// SDK, so a capture file can be replayed into it in tests to verify the
// mapping end-to-end. It is not thread-safe by design: the Claude SDK stream
// is sequential, and hooks for one session arrive in order.
//
// Agent model: the session's root agent always has id "main". Each Task tool
// call that starts a sub-agent gets the SDK's task_id as its agent id, and
// links to main through the Agent tool call that spawned it (tool_use_id).
// Assistant/user messages carry parent_tool_use_id, which names the Agent
// call whose sub-agent produced them; a null or absent value means main.

import { randomUUID } from 'node:crypto';
import { resolveEditPaths } from './editpaths.js';
import { create, fromJson, type JsonValue, type MessageInitShape } from '@bufbuild/protobuf';
import { ValueSchema, type Timestamp, type Value } from '@bufbuild/protobuf/wkt';
import { redactionValues } from './redact-values.js';
import {
  Activity,
  AgentEventSchema,
  AgentNodeSchema,
  AgentState,
  BackgroundTaskKind,
  BackgroundTaskSchema,
  CompactionPhase,
  CompactionTrigger,
  ContextUsageSchema,
  HookCategory,
  HookSource,
  PermissionOutcome,
  PermissionRequestedSchema,
  PermissionResolvedSchema,
  PermissionSuggestionSchema,
  QuestionAnsweredSchema,
  QuestionAskedSchema,
  SnapshotSchema,
  TaskSchema,
  TaskStatus,
  ToolCallSchema,
  ToolStatus,
  TurnFailure,
  UsageSchema,
  type AgentEvent,
  type AgentNode,
  PermissionAnswerer,
  type PermissionRequested,
  type QuestionAsked,
  type QuestionOutcome,
  type Snapshot,
} from './gen/huddle/harness/v1/harness_pb.js';

/** A standing rule offered with a permission request (PermissionSuggestion). */
export interface OfferedSuggestion {
  suggestionId: string;
  allow: boolean;
  rule: string;
  /** The rule in structured form (IMM-2417); an empty ruleContent is the whole tool. */
  toolName: string;
  ruleContent: string;
}

/** What the runner knows about a call it holds for a decision (IMM-2063). */
export interface PermissionAsk {
  requestId: string;
  /** The SDK's agent id for a sub-agent's call (canUseTool agentID); empty or unknown means main. */
  sdkAgentId?: string;
  toolName: string;
  toolInput: Record<string, unknown>;
  toolUseId: string;
  suggestions: OfferedSuggestion[];
}

/** One question as the runner read it from the SDK's AskUserQuestion input (IMM-2015). */
export interface AskedQuestion {
  question: string;
  header: string;
  multiSelect: boolean;
  options: { label: string; description: string }[];
}

/** What the runner knows about a question it holds for an answer (IMM-2015). */
export interface QuestionAsk {
  requestId: string;
  /** The SDK's agent id for a sub-agent's call; empty or unknown means main. */
  sdkAgentId?: string;
  toolUseId: string;
  questions: AskedQuestion[];
}

/** How one question was answered, for QuestionAnswered (IMM-2015). */
export interface AnsweredQuestion {
  question: string;
  selected: string[];
  custom: string;
  discuss: boolean;
  /** The text the model was given. */
  answer: string;
}

/** The id of the session's root agent in the contract. */
export const MAIN_AGENT_ID = 'main';

/**
 * How long a STOPPED or FAILED sub-agent stays in live state (the agents map
 * and so Snapshot) after it finishes (IMM-2584). Huddle's own tree has the
 * matching state.FinishedAgentTTL (harness/state/state.go); keep them equal.
 */
export const FINISHED_AGENT_TTL_MS = 10 * 60 * 1000;

/** ToolStarted.input_summary is capped at this many characters. */
const MAX_INPUT_SUMMARY_CHARS = 500;
/** ProviderError.message is capped at this many characters. */
const MAX_PROVIDER_ERROR_CHARS = 500;
/** BackgroundTask.description is cut to this many chars (harness.proto). */
const MAX_TASK_DESCRIPTION_CHARS = 200;
/** Hook.payload_json is capped at this many bytes. */
const MAX_HOOK_PAYLOAD_BYTES = 64 * 1024;
/** ToolStarted.input_json and ToolFinished.output are each capped at this many UTF-8 bytes (IMM-2409). */
export const MAX_TOOL_IO_BYTES = 16 * 1024;
/** What a secret value is replaced with in hook payloads. */
const REDACTED = '[redacted]';

export interface MapperOptions {
  /** The model the harness reports for every agent it runs. */
  model: string;
  /** The provider the harness reports for every agent it runs. */
  provider: string;
  /** Secret values to redact out of hook payloads. */
  secrets?: string[];
  /** Injectable clock, for deterministic tests. */
  now?: () => Date;
  /**
   * The SDK session is resumed from a transcript (Options.resume). Its
   * first result then carries the earlier containers' usage totals as well,
   * so that result cannot be split per turn (see usageDeltas).
   */
  resumed?: boolean;
  /**
   * Mints each turn's id (IMM-2209). A turn id must be unique within the
   * session across every harness launch that resumes it, so the default is
   * a random UUID; a counter would start again at 1 in each process. Tests
   * inject a counter so their expectations stay readable.
   */
  newTurnId?: () => string;
}

/** Cumulative usage for one model, as the SDK's result.modelUsage reports it. */
interface UsageTotals {
  input: number;
  output: number;
  cacheRead: number;
  cacheWrite: number;
  cost: number;
}

interface AgentRecord {
  parentAgentId: string;
  parentToolCallId: string;
  name: string;
  /**
   * The agent's model, '' when unknown (IMM-2624). A sub-agent starts with
   * the Agent tool's requested model or none, never its parent's by guess;
   * its first assistant message (message.model) then sets the real one.
   */
  model: string;
  /** True once an assistant message of this agent has named its model. */
  modelConfirmed?: boolean;
  provider: string;
  background: boolean;
  sessionId: string;
  state: AgentState;
  activity: Activity;
  /** The working directory last reported in WorkspaceChanged. */
  cwd: string;
  /** The task list, in creation order, as TaskUpdated last set it. */
  tasks: Map<string, { subject: string; status: TaskStatus }>;
  /** When the agent finished (ms since the epoch), set with a STOPPED or FAILED state (IMM-2584). */
  finishedAt?: number;
}

interface ToolRecord {
  agentId: string;
  name: string;
  finished: boolean;
  startedAt: Date;
  /** The Agent (Task) call's own `model` input, as given (IMM-2624). */
  requestedModel?: string;
}

/** A prompt sent to the CLI whose turn has not been named yet (IMM-2196). */
interface SentPrompt {
  /** The uuid it was sent with (SDKUserMessage.uuid), the key in Mapper.sent. */
  uuid: string;
  promptId: string;
  /** The prompt asked for a structured reply (Prompt.output_schema, IMM-2192). */
  structured: boolean;
  /** The check its reply gets after the SDK's, for a schema with patterns (IMM-2195). */
  check?: (value: unknown) => string | undefined;
  /**
   * The CLI took it up: its replay echo (SDKUserMessageReplay) arrived. The
   * CLI echoes a message exactly when it consumes it, at the start of its
   * turn or at a fold (measured), so a result after that names it or never
   * will.
   */
  consumed: boolean;
  /**
   * The id of the turn that was open when the prompt was sent, or '' when
   * none was (IMM-2209). A prompt sent into a running turn may be folded
   * into it or run after it, so that turn's result is no evidence that the
   * CLI skipped the prompt (see the NO_REPLAY guard in resultMessage).
   */
  sentDuring: string;
  /**
   * The id of the turn that was open when its echo arrived, or '' (IMM-2209).
   * The CLI may take a message off its queue for its next turn, and echo it,
   * before the running turn's result (sdk.d.ts: a turn's user_message_uuids
   * lists its folds, so one it does not list was not folded). Such a prompt
   * is spared once from MISSING_STAMP_REASON at that result.
   */
  echoedIn: string;
  /** Folded into the open turn by its echo alone, with no stamp naming it yet. */
  byEcho: boolean;
}

interface TurnRecord {
  active: boolean;
  turnId: string;
  promptId: string;
  /** The prompt asked for a structured reply (Prompt.output_schema, IMM-2192). */
  structured: boolean;
  /** The prompt's pattern check (IMM-2195): see SentPrompt.check. */
  check?: (value: unknown) => string | undefined;
  /** Prompts the CLI folded into this turn after it started (IMM-2196), in fold order. */
  folded: SentPrompt[];
  /**
   * The runner asked the CLI to interrupt this turn (InterruptTurn,
   * IMM-2026): a result that closes it as an error is then the interrupt's,
   * and fails the turn and every prompt folded into it with
   * TURN_INTERRUPTED. A result that closes it successfully stays a success:
   * the turn finished before the abort landed.
   */
  interrupted: boolean;
}

/**
 * The result's terminal_reason values that say the user's abort ended the
 * turn (sdk.d.ts: SDKResultSuccess and SDKResultError carry
 * `terminal_reason?: TerminalReason`, "Why the query loop terminated"; the
 * type lists 'aborted_streaming' and 'aborted_tools'). The CLI can report an
 * aborted turn with a success-shaped result (subtype success, is_error
 * false), so is_error alone cannot tell an interrupt from a finished turn.
 */
const ABORTED_TERMINAL_REASONS: ReadonlySet<string> = new Set(['aborted_streaming', 'aborted_tools']);

/** The reason a turn fails when an InterruptTurn cut it short (IMM-2026). */
export const TURN_INTERRUPTED_REASON = 'The turn was interrupted before it finished';

/**
 * The error of a CompactContext (IMM-2455) the CLI ended without compacting:
 * its /compact closed (a result, or the session going idle) with no
 * PostCompact and no failed compact status, so the context is as it was.
 */
export const COMPACT_NOT_DONE_REASON = 'The agent CLI finished the /compact command without compacting the context';

/** The error of a compaction whose failure the CLI gave no text for (system/status compact_result 'failed'). */
export const COMPACT_FAILED_REASON = 'The compaction failed';

/**
 * The reason a structured turn fails when the agent ended it without calling
 * the SDK's StructuredOutput tool: the SDK then reports success with no
 * structured_output (measured on agent-sdk 0.3.322: it reminds the model
 * once, then gives up), and an unstructured reply must not pass as success.
 */
export const NO_STRUCTURED_OUTPUT_REASON =
  'The agent ended a structured turn without a structured reply: the SDK returned no structured_output';

/** The reason prefix for a structured turn the SDK gave up on (error_max_structured_output_retries). */
export const STRUCTURED_RETRIES_REASON = 'The agent could not produce a reply matching the output schema';

/**
 * The reason a prompt fails when the CLI consumed it (its replay echo
 * arrived) and then closed a turn whose result does not name it in a
 * user_message_uuid stamp (IMM-2196): the reply, if any, cannot be told
 * apart from a turn nobody sent, and the harness does not guess by order.
 */
export const MISSING_STAMP_REASON =
  'The agent CLI answered without saying which message it was answering (no user_message_uuid), so the reply cannot be attributed to this message';

/**
 * The reason a prompt fails when a turn that could have answered it closed
 * while the CLI had neither echoed it nor stamped a turn with it, and the
 * session has never seen the CLI echo any message (IMM-2205). A CLI that
 * neither stamps nor replays (--replay-user-messages) would otherwise leave
 * the prompt unbound for good, and the runner holds every later prompt
 * behind it: a silent wedge. A healthy CLI echoes every message it takes up,
 * so the first echo disarms this for the rest of the session.
 */
export const NO_REPLAY_REASON =
  'The agent CLI ended a turn without echoing or naming any message (no replay echo, no user_message_uuid), so it cannot say which message it answered and this message failed instead of waiting for good';

/** What joins NO_REPLAY_REASON to an error result's own text, when the result that tripped it was an error. */
export const NO_REPLAY_SAID = '. The result was an error: ';

/** Loose initializer shape of the AgentEvent kind oneof (no $typeName needed). */
type EventKindInit = MessageInitShape<typeof AgentEventSchema>['kind'];

/**
 * Maps SDK messages and hook callbacks to contract AgentEvents.
 *
 * Events are returned in the order they should be sent; the caller appends
 * them to its outbound stream. seq numbers are per agent, starting at 1,
 * and Mapper is the only place that assigns them.
 */
export class Mapper {
  private readonly model: string;
  private readonly provider: string;
  private readonly secrets: string[];
  private readonly now: () => Date;

  private readonly agents = new Map<string, AgentRecord>();
  private readonly nextSeq = new Map<string, number>();
  private readonly tools = new Map<string, ToolRecord>();
  /**
   * Tools denied before the mapper saw their tool_use. A sub-agent's
   * PreToolUse fires before the assistant message that carries the call
   * (capture: claude-stream-parallel-write.jsonl, call_51e00las), so the
   * denial waits here and is applied when the tool starts.
   */
  private readonly pendingDenials = new Map<string, string>();
  /** The usable cloned repositories (IMM-3051): each is a workspace for Auto-accept edits (resolveEditPaths). */
  private editRoots: string[] = [];

  setEditRoots(roots: readonly string[]): void {
    this.editRoots = [...roots];
  }
  /**
   * Calls held for a decision (IMM-2063), by request id, in request order:
   * the owner and the PermissionRequested the hub was sent, which Snapshot
   * repeats so a resync keeps them answerable.
   */
  private readonly heldPermissions = new Map<string, { owner: string; request: PermissionRequested }>();
  /**
   * Questions held for an answer (IMM-2015), by request id, in request
   * order: the owner and the QuestionAsked the hub was sent, which Snapshot
   * repeats so a resync keeps them answerable.
   */
  private readonly heldQuestions = new Map<string, { owner: string; asked: QuestionAsked }>();
  /** tool_use id of an Agent tool call -> the sub-agent it spawned. */
  private readonly spawnedBy = new Map<string, string>();
  private readonly turn: TurnRecord = { active: false, turnId: '', promptId: '', structured: false, folded: [], interrupted: false };
  private readonly newTurnId: () => string;
  /**
   * Prompts sent and not yet bound to a turn, by the uuid they were sent
   * with (IMM-2196), in send order. A turn is a prompt's only when a frame
   * names that uuid; see bindStamps.
   */
  private readonly sent = new Map<string, SentPrompt>();
  /**
   * The CLI has echoed a message (an isReplay user frame) at least once in
   * this session (IMM-2205). Until it has, a result that closes while a
   * prompt is unconsumed may mean the CLI does not replay at all.
   */
  private replaySeen = false;
  /**
   * The runner is stopping (IMM-2209): a prompt the CLI takes in from here
   * on gets no PromptConsumed. An interrupt leaves queued messages to run
   * unless cancelled, so the CLI can still take one in while the query winds
   * down; Huddle then keeps it queued for the next launch, since nothing
   * will answer it in this one.
   */
  private stoppingNow = false;
  /**
   * A task_notification arrived while main had no turn open, and no result
   * has closed since (IMM-2205). It announces a turn the CLI runs on its own,
   * which may close before the CLI takes up a message sent meanwhile
   * (measured: the notice turn, or the zero-call result of a notice
   * redelivered on resume, comes first). A notification inside an open turn
   * is not counted: every sub-agent stop emits one, a foreground sub-agent's
   * included, and that one starts no turn of its own. It is a flag, not a
   * count, so notices the CLI batches into one turn are cleared by that
   * turn's one result.
   */
  private noticePending = false;
  /**
   * The background tasks last reported on main (IMM-2926), in payload order,
   * with the time each was first seen. The next payload is compared with it so
   * a repeat sends nothing, and the snapshot carries it.
   */
  private bgTasks: Array<{ id: string; kind: BackgroundTaskKind; description: string; startedAt: Date }> = [];
  private readonly bgFirstSeen = new Map<string, Date>();
  private sessionAnnounced = false;
  /**
   * The SDK's usage totals at the last result, by model (result.modelUsage),
   * and its total_cost_usd; null before the first result. A turn's usage is
   * the difference from these.
   */
  private usageBaseline = new Map<string, UsageTotals>();
  private costBaseline = 0;
  /** Set until the first result of a resumed session has been read. */
  private resumePending: boolean;
  /**
   * The compaction Huddle asked for (CompactContext, IMM-2455) while the
   * CLI runs its /compact: its request id, which the Compaction events of
   * main carry, and whether its FINISHED has been sent (PostCompact, or a
   * failed compact status). It is settled, and cleared, when the command
   * closes (compactSettled), which sends the FINISHED if none was sent yet.
   */
  private compaction: { requestId: string; finished: boolean; started: boolean } | undefined;
  /**
   * Set when a CompactContext was settled with a failed FINISHED while the
   * CLI had not sent its PostCompact: a manual PreCompact or PostCompact of
   * main that comes after belongs to that request, already answered, so it
   * is dropped rather than sent as a FINISHED with no request id. The
   * PostCompact clears it.
   */
  private lateManualCompaction = false;

  constructor(opts: MapperOptions) {
    this.resumePending = opts.resumed === true;
    this.newTurnId = opts.newTurnId ?? randomUUID;
    this.model = opts.model;
    this.provider = opts.provider;
    // Whole values, then the long lines of multi-line ones (redact-values.ts, IMM-2611).
    this.secrets = redactionValues(opts.secrets ?? []);
    this.now = opts.now ?? (() => new Date());
    this.agents.set(MAIN_AGENT_ID, {
      parentAgentId: '',
      parentToolCallId: '',
      name: MAIN_AGENT_ID,
      model: this.model,
      provider: this.provider,
      background: false,
      sessionId: '',
      state: AgentState.STARTING,
      activity: Activity.UNSPECIFIED,
      cwd: '',
      tasks: new Map(),
    });
  }

  /** Map one SDK stream message to contract events; [] when nothing to say. */
  message(m: unknown): AgentEvent[] {
    if (typeof m !== 'object' || m === null) return [];
    const rec = m as Record<string, unknown>;
    this.sweepFinished();
    const events = this.announceMain(str(rec.session_id));
    switch (rec.type) {
      case 'system':
        events.push(...this.systemMessage(rec));
        break;
      case 'assistant':
        events.push(...this.assistantMessage(rec));
        break;
      case 'user':
        events.push(...this.userMessage(rec));
        break;
      case 'result':
        events.push(...this.resultMessage(rec));
        break;
      case 'stream_event':
        events.push(...this.streamEvent(rec));
        break;
    }
    return events;
  }

  /**
   * SDKPartialAssistantMessage (IMM-2636), which the runner asks for with
   * includePartialMessages. Its `message_start` is the one signal that an
   * agent has begun a model call, so it is the one source of
   * Activity.MODEL_CALL; every other event of the stream (deltas, block
   * starts and stops) says nothing the contract keeps.
   *
   * parent_tool_use_id names the Agent call whose sub-agent is calling, else
   * null for main. Guards, each pinned by a mapper test:
   *  - a non-empty parent that is no known sub-agent is not main's call: ignored;
   *  - only a WORKING agent changes: an IDLE main (the call that opens a
   *    turn arrives before the turn opens), an AWAITING_PERMISSION agent and a
   *    finished one keep their state;
   *  - COMPACTING is not overwritten, and a repeat of MODEL_CALL is not sent
   *    again (the record mirrors the hub's, so the activity is already right).
   * After a tool result the next call's message_start sets MODEL_CALL again:
   * the hub shows TOOL while the tool is in flight (rule 5) and the stored
   * activity once it is not.
   */
  private streamEvent(rec: Record<string, unknown>): AgentEvent[] {
    const event = rec.event as Record<string, unknown> | null | undefined;
    if (event?.type !== 'message_start') return [];
    const parent = str(rec.parent_tool_use_id);
    const owner = this.ownerOf(parent);
    if (parent !== '' && owner === MAIN_AGENT_ID) return [];
    const record = this.agents.get(owner);
    if (!record || record.state !== AgentState.WORKING) return [];
    if (record.activity === Activity.COMPACTING || record.activity === Activity.MODEL_CALL) return [];
    return [this.stateChangedEvent(owner, AgentState.WORKING, Activity.MODEL_CALL)];
  }

  /**
   * Map one hook callback to contract events. toolUseId is the record-level
   * tool association the SDK provides alongside the hook (hook inputs do not
   * always carry it themselves).
   */
  hook(input: Record<string, unknown>, toolUseId?: string): AgentEvent[] {
    const name = str(input?.hook_event_name);
    this.sweepFinished();
    // The SDK fires UserPromptSubmit before system/init, so a hook can be the
    // first thing the mapper sees; main's AgentStarted must still be seq 1.
    const events = this.announceMain(str(input?.session_id));
    // A Hook with an empty name is invalid content in the contract.
    if (!name) return events;
    const owner = this.hookOwner(input);
    // The hooks Huddle has a typed event for get it first; every hook is also
    // forwarded raw as Hook below.
    events.push(...this.typedHook(owner, name, input));
    const payload = this.redactedPayload(input);
    // The input's own tool_use_id is authoritative, even when PreToolUse fires
    // before the assistant message that carries the tool_use. The record-level
    // toolUseId is only trusted for a tool we saw: the SDK also hands out
    // synthetic ids there (PostToolBatch "hook-*", Stop and SubagentStart
    // UUIDs).
    const fallback = toolUseId && this.tools.has(toolUseId) ? toolUseId : '';
    const toolId = str(input?.tool_use_id) || fallback;
    events.push(this.agentEvent(owner, {
      case: 'hook',
      value: {
        name,
        payloadJson: payload.json,
        truncated: payload.truncated,
        category: hookCategory(name),
        source: HookSource.HOOK,
        // The Claude SDK does not provide turn ids, so this stays empty.
        turnId: '',
        toolCallId: toolId,
        toolName: str(input?.tool_name),
        sdkAgentId: str(input?.agent_id),
        error: str(input?.error),
      },
    }));
    return events;
  }

  /**
   * The typed event for a hook that has one (IMM-2058): Compaction for
   * PreCompact and PostCompact, WorkspaceChanged for CwdChanged, TaskUpdated
   * for TaskCreated and TaskCompleted. Field names are the SDK's hook input
   * types (sdk.d.ts); a hook missing the field the event needs maps to
   * nothing, since the event would be invalid content.
   */
  private typedHook(owner: string, name: string, input: Record<string, unknown>): AgentEvent[] {
    const record = this.agents.get(owner)!;
    switch (name) {
      case 'PreCompact':
      case 'PostCompact': {
        const started = name === 'PreCompact';
        // Main's compaction while a CompactContext runs is its answer
        // (IMM-2455): the runner sends /compact only with no turn open and
        // nothing queued, so nothing else can be compacting main then.
        const ours = owner === MAIN_AGENT_ID && this.compaction !== undefined && !this.compaction.finished ? this.compaction : undefined;
        if (ours && started) ours.started = true;
        if (ours && !started) ours.finished = true;
        // The late half of a request already settled as failed (see
        // lateManualCompaction): Huddle has its FINISHED, so this is not sent.
        if (!ours && owner === MAIN_AGENT_ID && this.lateManualCompaction && compactionTrigger(input.trigger) === CompactionTrigger.MANUAL) {
          if (!started) this.lateManualCompaction = false;
          return [];
        }
        // Compaction STARTED makes the agent WORKING, compacting; FINISHED
        // ends the activity. COMPACTING is the only activity this harness
        // reports, so ending it means UNSPECIFIED.
        if (started) record.state = AgentState.WORKING;
        record.activity = started ? Activity.COMPACTING : Activity.UNSPECIFIED;
        return [
          this.agentEvent(owner, {
            case: 'compaction',
            value: {
              phase: started ? CompactionPhase.STARTED : CompactionPhase.FINISHED,
              trigger: compactionTrigger(input.trigger),
              requestId: ours?.requestId ?? '',
            },
          }),
        ];
      }
      case 'CwdChanged':
        return this.cwdEvents(owner, str(input.new_cwd));
      case 'TaskCreated':
      case 'TaskCompleted': {
        const taskId = str(input.task_id);
        if (!taskId) return [];
        const subject = str(input.task_subject);
        const status = name === 'TaskCreated' ? TaskStatus.PENDING : TaskStatus.COMPLETED;
        const task = record.tasks.get(taskId);
        record.tasks.set(taskId, { subject: subject || (task?.subject ?? ''), status });
        return [this.agentEvent(owner, { case: 'taskUpdated', value: { taskId, subject, status } })];
      }
      default:
        return [];
    }
  }

  /** WorkspaceChanged for a new working directory; [] when empty or unchanged. */
  private cwdEvents(agentId: string, cwd: string): AgentEvent[] {
    const record = this.agents.get(agentId)!;
    if (!cwd || cwd === record.cwd) return [];
    record.cwd = cwd;
    return [
      this.agentEvent(agentId, {
        case: 'workspaceChanged',
        value: { cwd, worktreePath: '', worktreeRemoved: false },
      }),
    ];
  }

  /**
   * Register the prompt about to be sent and return the uuid to send it
   * with (SDKUserMessage.uuid, IMM-2196). The CLI stamps that uuid, as
   * user_message_uuid, on the first frame of the turn that answers it, and
   * only that turn names the prompt; a turn no stamp names is unprompted.
   * The uuid is fresh per send, so a prompt id Huddle reuses, or one that is
   * not a UUID, still maps 1:1.
   */
  promptSent(promptId: string, structured = false, check?: (value: unknown) => string | undefined): string {
    const uuid = randomUUID();
    this.sent.set(uuid, { uuid, promptId, structured, check, consumed: false, sentDuring: this.turn.active ? this.turn.turnId : '', echoedIn: '', byEcho: false });
    return uuid;
  }

  /**
   * The runner is about to interrupt turn turnId (InterruptTurn, IMM-2026).
   * True, and the turn marked, only when that is the turn open right now;
   * false for a turn that finished, never started or is another turn, which
   * the runner then ignores.
   */
  interruptRequested(turnId: string): boolean {
    if (!this.turn.active || this.turn.turnId !== turnId) return false;
    this.turn.interrupted = true;
    return true;
  }

  /** The CLI refused the interrupt that interruptRequested marked: the turn runs on as it was. */
  interruptFailed(turnId: string): void {
    if (this.turn.active && this.turn.turnId === turnId) this.turn.interrupted = false;
  }

  /**
   * The runner is about to send /compact for CompactContext requestId
   * (IMM-2455); see compaction. It needs no turn open, which the runner
   * checks.
   */
  compactRequested(requestId: string): void {
    this.compaction = { requestId, finished: false, started: false };
    this.lateManualCompaction = false;
  }

  /** Whether the running CompactContext's compaction has STARTED (a PreCompact of main) and not FINISHED. */
  compactStarted(): boolean {
    return this.compaction !== undefined && this.compaction.started && !this.compaction.finished;
  }

  /** Whether a CompactContext's /compact is still running (compactRequested and not compactSettled). */
  compactPending(): boolean {
    return this.compaction !== undefined;
  }

  /**
   * A Compaction FINISHED for requestId with error, for a CompactContext the
   * runner refuses (IMM-2455): nothing ran, so nothing else changes.
   */
  compactRefused(requestId: string, error: string): AgentEvent[] {
    return [...this.announceMain(''), this.compactionFinished(requestId, this.redact(error))];
  }

  /**
   * Settle the running CompactContext (IMM-2455), when its /compact has
   * closed (a result, the CLI idle again, a bound passed, or the query
   * ended): its FINISHED with error when none was sent yet (error is then
   * the failure), and main IDLE again when no turn is open, since
   * Compaction STARTED made it WORKING and a /compact runs no turn. [] when
   * none is running.
   */
  compactSettled(error: string = COMPACT_NOT_DONE_REASON): AgentEvent[] {
    const c = this.compaction;
    if (!c) return [];
    this.compaction = undefined;
    const events: AgentEvent[] = [];
    if (!c.finished) {
      events.push(this.compactionFinished(c.requestId, this.redact(error)));
      this.lateManualCompaction = true;
    }
    if (!this.turn.active && !this.stoppingNow) events.push(this.stateChangedEvent(MAIN_AGENT_ID, AgentState.IDLE, Activity.UNSPECIFIED));
    return events;
  }

  /** Main's Compaction FINISHED, trigger MANUAL, for requestId with error (IMM-2455); ends a COMPACTING activity. */
  private compactionFinished(requestId: string, error: string): AgentEvent {
    const main = this.agents.get(MAIN_AGENT_ID)!;
    if (main.activity === Activity.COMPACTING) main.activity = Activity.UNSPECIFIED;
    return this.agentEvent(MAIN_AGENT_ID, {
      case: 'compaction',
      value: { phase: CompactionPhase.FINISHED, trigger: CompactionTrigger.MANUAL, requestId, error },
    });
  }

  /**
   * Main's ContextUsage (IMM-2455) from the SDK's Query.getContextUsage
   * answer (SDKControlGetContextUsageResponse, agent-sdk 0.3.322):
   * used_tokens is totalTokens, which the SDK documents as estimated
   * ("Estimated tokens in use", and detail 'summary' answers from the last
   * response's usage plus local estimates), and window_tokens rawMaxTokens,
   * the window that total is measured against (the model's window, or the
   * smaller one the SDK compacts at), maxTokens when that is absent. []
   * for an answer without a usable count.
   */
  contextUsage(r: unknown): AgentEvent[] {
    if (typeof r !== 'object' || r === null) return [];
    const rec = r as Record<string, unknown>;
    const used = rec.totalTokens;
    if (typeof used !== 'number' || !Number.isFinite(used) || used < 0) return [];
    const window = [rec.rawMaxTokens, rec.maxTokens].find((v): v is number => typeof v === 'number' && Number.isFinite(v) && v > 0) ?? 0;
    return [
      ...this.announceMain(''),
      this.agentEvent(MAIN_AGENT_ID, {
        case: 'contextUsage',
        value: create(ContextUsageSchema, {
          usedTokens: BigInt(Math.round(used)),
          windowTokens: BigInt(Math.round(window)),
          estimated: true,
          model: str(rec.model),
        }),
      }),
    ];
  }

  /** The runner began stopping: see stoppingNow. */
  stopping(): void {
    this.stoppingNow = true;
  }

  /**
   * Mark p taken in, with its PromptConsumed (IMM-2209): exactly once per
   * prompt, whichever comes first of its echo and a stamp naming it (a CLI
   * may stamp before it echoes, or not echo at all), and none once the
   * runner is stopping.
   */
  private consume(p: SentPrompt, events: AgentEvent[]): void {
    if (p.consumed) return;
    p.consumed = true;
    if (!this.stoppingNow) events.push(this.agentEvent(MAIN_AGENT_ID, { case: 'promptConsumed', value: { promptId: p.promptId } }));
  }

  /** The uuids of the prompts sent and not yet bound to a turn, in send order (for tests and diagnostics). */
  unboundPromptUuids(): string[] {
    return [...this.sent.keys()];
  }

  /**
   * The SDK query reading this session's frames ended, by itself or because
   * the runner replaced or stopped it (IMM-2205). A pending notice belonged
   * to that query's CLI process, so it must not excuse the next query's
   * first result: a notice the new process redelivers announces itself with
   * its own task_notification (measured on resume).
   */
  queryEnded(): void {
    this.noticePending = false;
  }

  /** Whether a turn has started and not yet completed. */
  turnOpen(): boolean {
    return this.turn.active;
  }

  /** The SDK session id main runs in, from the stream; empty before the first message. */
  sessionId(): string {
    return this.agents.get(MAIN_AGENT_ID)!.sessionId;
  }

  /**
   * End the open turn, and every prompt sent but not yet bound to one, as
   * failed with error (IMM-2192): the SDK query that was running them ended
   * without a result, so no result will. Each unbound prompt gets a turn of
   * its own that starts and fails at once. [] when nothing is open. failure
   * goes on every TurnCompleted it sends (TurnFailure.STOPPED for a stop).
   */
  failOpenTurn(error: string, failure = TurnFailure.UNSPECIFIED): AgentEvent[] {
    this.queryEnded();
    const events: AgentEvent[] = [];
    if (this.turn.active) this.closeTurn(events, () => ({ success: false, error: this.redact(error), failure }));
    const unbound = [...this.sent.values()];
    this.sent.clear();
    for (const p of unbound) events.push(...this.failPrompt(p.promptId, p.structured, error, failure));
    return events;
  }

  /**
   * Fail a prompt that has no turn of its own and will not get one (a
   * schema the SDK can never satisfy, a swap wait that ran out, a prompt the
   * CLI consumed without naming it): a TurnStarted and a failed
   * TurnCompleted under a turn id of its own. It never touches the open
   * turn, which may be one the CLI runs on its own (a notification turn)
   * when a swap wait runs out; then main is left WORKING in it, and the
   * prompt's turn sends no state of its own.
   */
  failPrompt(promptId: string, structured: boolean, error: string, failure = TurnFailure.UNSPECIFIED): AgentEvent[] {
    // structured has no bearing on a failure; it stays in the signature so
    // every caller says which kind of prompt failed.
    void structured;
    const events: AgentEvent[] = [];
    const busy = this.turn.active;
    const turnId = this.newTurnId();
    events.push(this.agentEvent(MAIN_AGENT_ID, { case: 'turnStarted', value: { turnId, promptId } }));
    if (!busy) events.push(this.stateChangedEvent(MAIN_AGENT_ID, AgentState.WORKING, Activity.UNSPECIFIED));
    events.push(this.agentEvent(MAIN_AGENT_ID, { case: 'turnCompleted', value: { turnId, promptId, success: false, error: this.redact(error), failure } }));
    if (!busy) events.push(this.stateChangedEvent(MAIN_AGENT_ID, AgentState.IDLE, Activity.UNSPECIFIED));
    return events;
  }

  /**
   * main's StateChanged{IDLE} with reason, while a prompt waits to start
   * (IMM-2192). The runner calls it only with no turn open.
   */
  mainWaiting(reason: string): AgentEvent[] {
    return [...this.announceMain(''), this.stateChangedEvent(MAIN_AGENT_ID, AgentState.IDLE, Activity.UNSPECIFIED, this.redact(reason))];
  }

  /**
   * End every sub-agent still running with AgentFinished{FAILED} and reason,
   * leaving main as it is (IMM-2192): the SDK query that ran them has ended,
   * and a sub-agent does not outlive its query's process. FAILED, not
   * STOPPED, because the contract reads STOPPED as finished cleanly.
   */
  failSubagents(reason: string): AgentEvent[] {
    const events: AgentEvent[] = [];
    // reason is one of the runner's constants, so there is nothing to redact.
    const error = reason;
    for (const [agentId, record] of this.agents) {
      if (agentId === MAIN_AGENT_ID) continue;
      if (record.state === AgentState.STOPPED || record.state === AgentState.FAILED) continue;
      record.state = AgentState.FAILED;
      record.finishedAt = this.now().getTime();
      record.activity = Activity.UNSPECIFIED;
      events.push(this.agentEvent(agentId, { case: 'agentFinished', value: { state: AgentState.FAILED, error } }));
    }
    return events;
  }

  /**
   * A PreToolUse hook answered deny: finish the tool as DENIED exactly once.
   * The SDK's later tool_result for the same id (if any) is then ignored.
   */
  denied(toolUseId: string, reason: string): AgentEvent[] {
    if (!toolUseId) return [];
    const tool = this.tools.get(toolUseId);
    if (!tool) {
      // Not seen yet: apply the denial when its tool_use arrives.
      this.pendingDenials.set(toolUseId, reason);
      return [];
    }
    if (tool.finished) return [];
    tool.finished = true;
    return [
      this.agentEvent(tool.agentId, {
        case: 'toolFinished',
        value: { toolCallId: toolUseId, status: ToolStatus.DENIED, error: reason },
      }),
    ];
  }

  /**
   * A gated tool is held for a human decision (IMM-2063): emit the
   * PermissionRequested the hub answers with a PermissionDecision, and flip
   * the owner to AWAITING_PERMISSION unless an earlier held call already
   * did. The input goes whole, redacted, cut only past 64 KiB with
   * inputTruncated set.
   */
  permissionRequested(ask: PermissionAsk): AgentEvent[] {
    const owner = this.hookOwner({ agent_id: ask.sdkAgentId ?? '' });
    const input = this.redactedPayload(ask.toolInput ?? {});
    // The real paths Auto-accept edits compares (IMM-2579), resolved against
    // the cwd this mapper last reported for the owner, which is the cwd the
    // server holds for it.
    const real = resolveEditPaths(ask.toolName, ask.toolInput, this.agents.get(owner)?.cwd ?? '', this.editRoots);
    const request = create(PermissionRequestedSchema, {
      requestId: ask.requestId,
      toolCallId: ask.toolUseId,
      toolName: ask.toolName,
      inputJson: input.json,
      inputTruncated: input.truncated,
      targetRealPath: real.target,
      cwdRealPath: real.cwd,
      suggestions: ask.suggestions.map((sg) => create(PermissionSuggestionSchema, sg)),
    });
    this.heldPermissions.set(ask.requestId, { owner, request });
    const events: AgentEvent[] = [];
    if (this.agents.get(owner)?.state !== AgentState.AWAITING_PERMISSION) {
      events.push(this.stateChangedEvent(owner, AgentState.AWAITING_PERMISSION, Activity.UNSPECIFIED, 'permission_requested'));
    }
    events.push(this.agentEvent(owner, { case: 'permissionRequested', value: request }));
    return events;
  }

  /**
   * A call a standing project rule allowed (IMM-2417): a PermissionRequested
   * and its PermissionResolved, answered by RULE with the rule's text. It
   * holds nothing and sets no state, so the agent never reads
   * AWAITING_PERMISSION for it; the pair is the record the stream shows.
   */
  ruleAllowed(ask: PermissionAsk, rule: string, ruleTier = ''): AgentEvent[] {
    const owner = this.hookOwner({ agent_id: ask.sdkAgentId ?? '' });
    const input = this.redactedPayload(ask.toolInput ?? {});
    const request = create(PermissionRequestedSchema, {
      requestId: ask.requestId,
      toolCallId: ask.toolUseId,
      toolName: ask.toolName,
      inputJson: input.json,
      inputTruncated: input.truncated,
      suggestions: [],
    });
    const value = create(PermissionResolvedSchema, {
      requestId: ask.requestId,
      outcome: PermissionOutcome.ALLOWED,
      answeredBy: PermissionAnswerer.RULE,
      rule,
      ruleTier,
    });
    return [
      this.agentEvent(owner, { case: 'permissionRequested', value: request }),
      this.agentEvent(owner, { case: 'permissionResolved', value }),
    ];
  }

  /**
   * A held call is no longer waiting (IMM-2063): emit PermissionResolved
   * and, once the owner holds no other call, flip it back to WORKING. While
   * some but not all of an agent's calls are answered it stays
   * AWAITING_PERMISSION. An unknown request id yields nothing. audit is
   * the applied decision's answered_by and answerer (IMM-2011), left unset
   * for a cancel.
   */
  permissionResolved(
    requestId: string,
    outcome: PermissionOutcome,
    audit?: { answeredBy: PermissionAnswerer; answerer: string },
  ): AgentEvent[] {
    const held = this.heldPermissions.get(requestId);
    if (!held) return [];
    this.heldPermissions.delete(requestId);
    const value = create(PermissionResolvedSchema, { requestId, outcome, ...(audit ?? {}) });
    const events = [this.agentEvent(held.owner, { case: 'permissionResolved', value })];
    if (!this.holds(held.owner) && this.agents.get(held.owner)?.state === AgentState.AWAITING_PERMISSION) {
      events.push(this.stateChangedEvent(held.owner, AgentState.WORKING, Activity.UNSPECIFIED, 'permission_resolved'));
    }
    return events;
  }

  /** Whether the agent still holds a call or a question for a person. */
  private holds(owner: string): boolean {
    return (
      [...this.heldPermissions.values()].some((h) => h.owner === owner) ||
      [...this.heldQuestions.values()].some((h) => h.owner === owner)
    );
  }

  /**
   * The agent asks a person questions (IMM-2015, the SDK's AskUserQuestion):
   * emit the QuestionAsked the hub answers with a QuestionAnswer, and flip
   * the owner to AWAITING_PERMISSION unless something it holds already did,
   * as permissionRequested does. Question and option text is redacted of
   * the harness's secrets.
   */
  questionAsked(ask: QuestionAsk): AgentEvent[] {
    const owner = this.hookOwner({ agent_id: ask.sdkAgentId ?? '' });
    const asked = create(QuestionAskedSchema, {
      requestId: ask.requestId,
      toolCallId: ask.toolUseId,
      questions: ask.questions.map((q) => ({
        question: this.redact(q.question),
        header: this.redact(q.header),
        multiSelect: q.multiSelect,
        options: q.options.map((o) => ({ label: this.redact(o.label), description: this.redact(o.description) })),
      })),
    });
    this.heldQuestions.set(ask.requestId, { owner, asked });
    const events: AgentEvent[] = [];
    if (this.agents.get(owner)?.state !== AgentState.AWAITING_PERMISSION) {
      events.push(this.stateChangedEvent(owner, AgentState.AWAITING_PERMISSION, Activity.UNSPECIFIED, 'question_asked'));
    }
    events.push(this.agentEvent(owner, { case: 'questionAsked', value: asked }));
    return events;
  }

  /**
   * A held question is no longer waiting (IMM-2015): emit QuestionAnswered
   * with how each question was answered and, once the owner holds nothing
   * else, flip it back to WORKING. An unknown request id yields nothing.
   */
  questionAnswered(
    requestId: string,
    outcome: QuestionOutcome,
    answers: AnsweredQuestion[] = [],
    audit?: { answeredBy: PermissionAnswerer; answerer: string },
  ): AgentEvent[] {
    const held = this.heldQuestions.get(requestId);
    if (!held) return [];
    this.heldQuestions.delete(requestId);
    const value = create(QuestionAnsweredSchema, {
      requestId,
      outcome,
      answers: answers.map((a) => ({
        question: this.redact(a.question),
        selected: a.selected.map((s) => this.redact(s)),
        custom: this.redact(a.custom),
        discuss: a.discuss,
        answer: this.redact(a.answer),
      })),
      ...(audit ?? {}),
    });
    const events = [this.agentEvent(held.owner, { case: 'questionAnswered', value })];
    if (!this.holds(held.owner) && this.agents.get(held.owner)?.state === AgentState.AWAITING_PERMISSION) {
      events.push(this.stateChangedEvent(held.owner, AgentState.WORKING, Activity.UNSPECIFIED, 'question_answered'));
    }
    return events;
  }

  /** s with every secret value replaced. */
  private redact(s: string): string {
    let out = s;
    for (const secret of this.secrets) out = out.split(secret).join(REDACTED);
    return out;
  }

  /**
   * Drop finished sub-agents from live state once FINISHED_AGENT_TTL_MS has
   * passed since they finished (IMM-2584). Never main, never an agent that
   * is not STOPPED or FAILED, and never one something live still names: a
   * child still in the map (a running child, or a finished one not yet
   * swept), a held permission or question, or a tool in flight. The event
   * stream is untouched: only the map Snapshot reads, and the per-agent
   * bookkeeping that would otherwise grow with it, go. Runs on every
   * message, hook and snapshot, so the map is bounded without a timer.
   */
  private sweepFinished(): void {
    const now = this.now().getTime();
    for (;;) {
      let removed = false;
      for (const [agentId, record] of this.agents) {
        if (agentId === MAIN_AGENT_ID) continue;
        if (record.state !== AgentState.STOPPED && record.state !== AgentState.FAILED) continue;
        if (record.finishedAt === undefined || now - record.finishedAt < FINISHED_AGENT_TTL_MS) continue;
        if (this.referenced(agentId)) continue;
        this.agents.delete(agentId);
        this.nextSeq.delete(agentId);
        // The Agent call that spawned it, once that call is over.
        if (this.tools.get(record.parentToolCallId)?.finished) this.tools.delete(record.parentToolCallId);
        for (const [id, t] of this.tools) if (t.agentId === agentId) this.tools.delete(id);
        for (const [id, owner] of this.spawnedBy) if (owner === agentId) this.spawnedBy.delete(id);
        removed = true;
      }
      // A removed parent frees nothing for its children, but a removed
      // child frees its parent, so go round again until stable.
      if (!removed) return;
    }
  }

  private referenced(agentId: string): boolean {
    for (const r of this.agents.values()) if (r.parentAgentId === agentId) return true;
    for (const h of this.heldPermissions.values()) if (h.owner === agentId) return true;
    for (const h of this.heldQuestions.values()) if (h.owner === agentId) return true;
    for (const t of this.tools.values()) if (t.agentId === agentId && !t.finished) return true;
    return false;
  }

  /** Build the Snapshot for a Huddle SnapshotRequest. */
  snapshot(requestId: string): Snapshot {
    this.sweepFinished();
    const takenAt = timestamp(this.now());
    const agents: AgentNode[] = [];
    for (const [agentId, record] of this.agents) {
      const toolsInFlight = [...this.tools.entries()]
        .filter(([id, t]) => t.agentId === agentId && !t.finished)
        .map(([id, t]) =>
          create(ToolCallSchema, {
            toolCallId: id,
            name: t.name,
            status: ToolStatus.RUNNING,
            startedAt: timestamp(t.startedAt),
          }),
        );
      agents.push(
        create(AgentNodeSchema, {
          agentId,
          parentAgentId: record.parentAgentId,
          parentToolCallId: record.parentToolCallId,
          name: record.name,
          model: record.model,
          provider: record.provider,
          state: record.state,
          toolsInFlight,
          lastSeq: BigInt((this.nextSeq.get(agentId) ?? 1) - 1),
          updatedAt: takenAt,
          sessionId: record.sessionId,
          background: record.background,
          activity: record.activity,
          cwd: record.cwd,
          // Claude reports no worktrees (WorktreeCreate and WorktreeRemove
          // are not registered, see runner.ts), so worktreePath stays empty.
          worktreePath: '',
          tasks: [...record.tasks].map(([taskId, t]) =>
            create(TaskSchema, { taskId, subject: t.subject, status: t.status }),
          ),
          backgroundTasks: agentId === MAIN_AGENT_ID ? this.bgTasks.map((t) => this.backgroundTaskMessage(t)) : [],
          pendingPermissions: [...this.heldPermissions.values()]
            .filter((h) => h.owner === agentId)
            .map((h) => h.request),
          pendingQuestions: [...this.heldQuestions.values()]
            .filter((h) => h.owner === agentId)
            .map((h) => h.asked),
        }),
      );
    }
    return create(SnapshotSchema, { requestId, takenAt, agents });
  }

  /**
   * On the way out (a SIGTERM, say) end every agent that has not finished yet
   * with AgentFinished{STOPPED}, so Huddle does not see the harness disappear
   * with agents still working. Already-finished agents are left alone, and a
   * second call yields nothing.
   */
  finishAll(): AgentEvent[] {
    const events = this.announceMain('');
    for (const [agentId, record] of this.agents) {
      if (record.state === AgentState.STOPPED || record.state === AgentState.FAILED) continue;
      record.state = AgentState.STOPPED;
      record.finishedAt = this.now().getTime();
      record.activity = Activity.UNSPECIFIED;
      events.push(
        this.agentEvent(agentId, {
          case: 'agentFinished',
          value: { state: AgentState.STOPPED, error: '' },
        }),
      );
    }
    return events;
  }

  private systemMessage(rec: Record<string, unknown>): AgentEvent[] {
    switch (rec.subtype) {
      case 'init':
        return this.initMessage(rec);
      case 'task_started':
        return this.taskStarted(rec);
      case 'task_notification':
        if (!this.turn.active) this.noticePending = true;
        return this.taskNotification(rec);
      case 'task_progress':
        return this.taskProgress(rec);
      case 'session_state_changed':
        return this.sessionStateChanged(rec);
      case 'background_tasks_changed':
        return Array.isArray(rec.tasks) ? this.backgroundTasksChanged(rec.tasks) : [];
      case 'api_retry':
        return this.apiRetry(rec);
      case 'status':
        // IMM-2455: a CompactContext's /compact that failed says so here
        // (sdk.d.ts SDKStatusMessage compact_result, compact_error). It is
        // settled when the command closes.
        if (rec.compact_result === 'failed' && this.compaction && !this.compaction.finished) {
          this.compaction.finished = true;
          return [this.compactionFinished(this.compaction.requestId, this.redact(str(rec.compact_error) || COMPACT_FAILED_REASON))];
        }
        return [];
      default:
        // thinking_tokens and the rest have no
        // contract counterpart.
        return [];
    }
  }

  /**
   * main's AgentStarted, exactly once, before any other main event. The
   * contract requires AgentStarted at seq 1, and in every capture the
   * UserPromptSubmit hook arrives before system/init, so this runs from
   * whichever of message() and hook() is called first. Every SDK message and
   * hook input carries session_id, so the announcement names it; a later
   * init with a session id only updates the record (Snapshot carries it).
   */
  private announceMain(sessionId: string): AgentEvent[] {
    const main = this.agents.get(MAIN_AGENT_ID)!;
    if (sessionId && !main.sessionId) main.sessionId = sessionId;
    if (this.sessionAnnounced) return [];
    this.sessionAnnounced = true;
    return [this.agentEvent(MAIN_AGENT_ID, { case: 'agentStarted', value: this.agentStartedValue(main) })];
  }

  private initMessage(rec: Record<string, unknown>): AgentEvent[] {
    // announceMain already ran for this message; init carries the
    // authoritative session id, and the session's working directory, which
    // is main's first cwd (CwdChanged reports only changes).
    const sessionId = str(rec.session_id);
    if (sessionId) this.agents.get(MAIN_AGENT_ID)!.sessionId = sessionId;
    return this.cwdEvents(MAIN_AGENT_ID, str(rec.cwd));
  }

  /**
   * IMM-2926: main's BackgroundTasksChanged from a system/background_tasks_changed
   * payload (REPLACE semantics: the whole live list). Ambient tasks (watchers
   * that are not activity) are left out, and so is a payload that leaves the
   * list as it was, so it costs a seq only when something changed. A task's
   * started_at is when this mapper first saw its id.
   */
  private backgroundTasksChanged(tasks: unknown[]): AgentEvent[] {
    const now = this.now();
    const next: typeof this.bgTasks = [];
    for (const t of tasks) {
      if (t === null || typeof t !== 'object') continue;
      const r = t as Record<string, unknown>;
      const id = str(r.task_id);
      if (r.ambient === true || id === '') continue;
      if (!this.bgFirstSeen.has(id)) this.bgFirstSeen.set(id, now);
      next.push({ id, kind: backgroundKind(str(r.task_type)), description: this.shortDescription(str(r.description)), startedAt: this.bgFirstSeen.get(id)! });
    }
    return this.setBackgroundTasks(next);
  }

  /**
   * The runner's word that the query that reported the background tasks has
   * ended (IMM-2926): they die with it, so the list clears. [] when none was
   * reported.
   */
  backgroundTasksEnded(): AgentEvent[] {
    return this.setBackgroundTasks([]);
  }

  private setBackgroundTasks(next: typeof this.bgTasks): AgentEvent[] {
    const same = (a: (typeof next)[number], b: (typeof next)[number]) => a.id === b.id && a.kind === b.kind && a.description === b.description;
    if (next.length === this.bgTasks.length && next.every((t, i) => same(t, this.bgTasks[i]!))) return [];
    this.bgTasks = next;
    for (const id of [...this.bgFirstSeen.keys()]) if (!next.some((t) => t.id === id)) this.bgFirstSeen.delete(id);
    return [this.agentEvent(MAIN_AGENT_ID, { case: 'backgroundTasksChanged', value: { tasks: next.map((t) => this.backgroundTaskMessage(t)) } })];
  }

  private backgroundTaskMessage(t: (typeof this.bgTasks)[number]) {
    return create(BackgroundTaskSchema, { taskId: t.id, kind: t.kind, description: t.description, startedAt: timestamp(t.startedAt) });
  }

  /** A task description for the contract: secrets redacted, whitespace collapsed, at most 200 chars. */
  private shortDescription(text: string): string {
    let out = text;
    for (const secret of this.secrets) out = out.split(secret).join(REDACTED);
    out = out.replace(/\s+/g, ' ').trim();
    return [...out].length <= MAX_TASK_DESCRIPTION_CHARS ? out : [...out].slice(0, MAX_TASK_DESCRIPTION_CHARS - 3).join('') + '...';
  }

  private taskStarted(rec: Record<string, unknown>): AgentEvent[] {
    const agentId = str(rec.task_id);
    if (!agentId) return [];
    // IMM-2583: system/task_started is not only for sub-agents. A background
    // Bash is task_type 'local_bash' (also 'monitor', 'local_workflow',
    // 'mcp_task'; sdk.d.ts SDKTaskStartedMessage.task_type). Only
    // 'local_agent' is a sub-agent. A record with no task_type (an older CLI)
    // stays an agent, as before. task_notification and task_progress carry no
    // task_type, but they only act on ids registered here, so a task dropped
    // here is dropped throughout. The owning Bash call keeps its own tool
    // events, and the model's turn reports the command's outcome.
    const taskType = str(rec.task_type);
    if (taskType !== '' && taskType !== 'local_agent') return [];
    const toolCallId = str(rec.tool_use_id);
    const parent = this.tools.get(toolCallId)?.agentId ?? MAIN_AGENT_ID;
    if (!this.agents.has(agentId)) {
      this.agents.set(agentId, {
        parentAgentId: parent,
        parentToolCallId: toolCallId,
        name: str(rec.subagent_type),
        model: this.requestedModel(toolCallId, parent),
        provider: this.provider,
        background: rec.is_backgrounded === true,
        sessionId: '',
        state: AgentState.WORKING,
        activity: Activity.UNSPECIFIED,
        cwd: '',
        tasks: new Map(),
      });
      this.spawnedBy.set(toolCallId, agentId);
      return [
        this.agentEvent(agentId, { case: 'agentStarted', value: this.agentStartedValue(this.agents.get(agentId)!) }),
        this.stateChangedEvent(agentId, AgentState.WORKING, Activity.UNSPECIFIED),
      ];
    }
    // Re-announced task: report the state change only.
    return [this.stateChangedEvent(agentId, AgentState.WORKING, Activity.UNSPECIFIED)];
  }

  private taskNotification(rec: Record<string, unknown>): AgentEvent[] {
    const agentId = str(rec.task_id);
    const record = this.agents.get(agentId);
    if (!agentId || !record || agentId === MAIN_AGENT_ID) return [];
    // A sub-agent finishes once; a repeated notification says nothing new.
    if (record.state === AgentState.STOPPED || record.state === AgentState.FAILED) return [];
    const completed = rec.status === 'completed';
    const state = completed ? AgentState.STOPPED : AgentState.FAILED;
    record.state = state;
    record.finishedAt = this.now().getTime();
    return [
      this.agentEvent(agentId, {
        case: 'agentFinished',
        value: { state, error: completed ? '' : str(rec.summary) },
      }),
    ];
  }

  /**
   * system/task_progress is the running progress of the sub-agent that owns
   * the task (IMM-2064). The task id is the sub-agent's id, as in
   * taskStarted; a task this mapper never saw start, or one already
   * finished, maps to nothing. Absent fields map to ''.
   */
  private taskProgress(rec: Record<string, unknown>): AgentEvent[] {
    const agentId = str(rec.task_id);
    const record = this.agents.get(agentId);
    if (!agentId || !record || agentId === MAIN_AGENT_ID) return [];
    if (record.state === AgentState.STOPPED || record.state === AgentState.FAILED) return [];
    return [
      this.agentEvent(agentId, {
        case: 'progress',
        value: { summary: str(rec.summary), lastTool: str(rec.last_tool_name) },
      }),
    ];
  }

  private sessionStateChanged(rec: Record<string, unknown>): AgentEvent[] {
    if (rec.state === 'running' && this.agents.get(MAIN_AGENT_ID)!.state === AgentState.AWAITING_PERMISSION) {
      // The permission prompt was answered and the SDK said so: without this,
      // main would read AWAITING_PERMISSION until the turn's result.
      return [this.stateChangedEvent(MAIN_AGENT_ID, AgentState.WORKING, Activity.UNSPECIFIED)];
    }
    if (rec.state !== 'requires_action') return [];
    return [
      this.stateChangedEvent(
        MAIN_AGENT_ID,
        AgentState.AWAITING_PERMISSION,
        Activity.UNSPECIFIED,
        'requires_action',
      ),
    ];
  }

  /**
   * SDKAPIRetryMessage: a provider call failed with a retryable error and the
   * SDK will try again after retry_delay_ms. error_status is null when there
   * was no HTTP answer at all. The SDK names no agent on it, so it belongs
   * to the agent whose Agent call it carries, else main.
   */
  private apiRetry(rec: Record<string, unknown>): AgentEvent[] {
    const owner = this.ownerOf(str(rec.parent_tool_use_id));
    const events: AgentEvent[] = [];
    // A retry starts no turn (IMM-2196): it carries no user_message_uuid, so
    // it cannot say whether it is a prompt's turn or one nobody sent. The
    // turn starts at its first assistant message, which the CLI stamps.
    const status = httpStatus(rec.error_status);
    const kind = str(rec.error);
    const attempt = count(rec.attempt);
    const maxRetries = count(rec.max_retries);
    const delay = count(rec.retry_delay_ms);
    const noResponse = rec.no_response as Record<string, unknown> | null | undefined;
    const what = [
      kind || 'error',
      status ? `HTTP ${status}` : noResponse ? `no response in ${count(noResponse.waited_ms)} ms` : 'no HTTP response',
    ].join(', ');
    const retry = maxRetries ? `retry ${attempt} of ${maxRetries}` : `retry ${attempt}`;
    events.push(
      this.agentEvent(owner, {
        case: 'providerError',
        value: {
          statusCode: status,
          kind,
          message: this.shortText(`${what}; ${retry} in ${delay} ms`),
          retrying: true,
          attempt,
          maxRetries,
          retryDelayMs: delay,
        },
      }),
    );
    return events;
  }

  private assistantMessage(rec: Record<string, unknown>): AgentEvent[] {
    const owner = this.ownerOf(str(rec.parent_tool_use_id));
    const events: AgentEvent[] = [];
    if (owner === MAIN_AGENT_ID) this.bindStamps(rec, events, true);
    const content = (rec.message as Record<string, unknown> | null)?.content;
    // IMM-2624: the first assistant message of an agent names the model it
    // really ran on. A message whose parent call is not a known sub-agent is
    // attributed to main by ownerOf, but it is not main's: it names nothing.
    if (owner !== MAIN_AGENT_ID || str(rec.parent_tool_use_id) === '') {
      events.push(...this.confirmModel(owner, str((rec.message as Record<string, unknown> | null)?.model), str(rec.error) !== ''));
    }
    // An assistant message with error set is the SDK's synthetic message for
    // a provider call it gave up on: its text is the error, not model output,
    // so it becomes a ProviderError instead of a Message.
    const failed = str(rec.error);
    if (failed) {
      const text = Array.isArray(content)
        ? content
            .filter((b): b is Record<string, unknown> => typeof b === 'object' && b !== null && b.type === 'text')
            .map((b) => str(b.text))
            .join(' ')
        : '';
      events.push(
        this.agentEvent(owner, {
          case: 'providerError',
          value: {
            statusCode: apiErrorStatus(text),
            kind: failed,
            message: this.shortText(text || failed),
            retrying: false,
            attempt: 0,
            maxRetries: 0,
            retryDelayMs: 0,
          },
        }),
      );
    }
    if (!Array.isArray(content)) return events;
    for (const block of content) {
      if (typeof block !== 'object' || block === null) continue;
      const b = block as Record<string, unknown>;
      if (b.type === 'text') {
        if (failed) continue;
        events.push(this.agentEvent(owner, { case: 'message', value: { text: str(b.text) } }));
      } else if (b.type === 'thinking') {
        // IMM-2013: the model's reasoning, kept apart from its answer so a
        // reader can hide it. redacted_thinking is encrypted and has no
        // text, so it is not sent; neither is an empty thinking block.
        const text = str(b.thinking);
        if (failed || !text) continue;
        events.push(this.agentEvent(owner, { case: 'thought', value: { text } }));
      } else if (b.type === 'tool_use') {
        const id = str(b.id);
        if (!id) continue;
        const name = str(b.name);
        // Legacy since IMM-2655: the SDK's Agent and Task tools are not offered, so
        // no new session reaches this; kept for recorded fixtures and any task_started the CLI still emits.
        const requested = (name === 'Agent' || name === 'Task') && isRecord(b.input) ? str(b.input.model) : '';
        this.tools.set(id, { agentId: owner, name, finished: false, startedAt: this.now(), requestedModel: requested });
        const input = this.redactedPayload((b.input ?? {}) as Record<string, unknown>, MAX_TOOL_IO_BYTES);
        events.push(
          this.agentEvent(owner, {
            case: 'toolStarted',
            value: { toolCallId: id, name, inputSummary: this.redactedSummary(b.input), inputJson: input.json, inputTruncated: input.truncated },
          }),
        );
        const reason = this.pendingDenials.get(id);
        if (reason !== undefined) {
          this.pendingDenials.delete(id);
          events.push(...this.denied(id, reason));
        }
      }
      // redacted_thinking and other block kinds have no contract counterpart.
    }
    return events;
  }

  private userMessage(rec: Record<string, unknown>): AgentEvent[] {
    const events: AgentEvent[] = [];
    // SDKUserMessageReplay (--replay-user-messages, which the runner sets):
    // the CLI echoes a message it sent with the message's own uuid, exactly
    // when it consumes it (measured: just before the first assistant message
    // of its turn, or between tool rounds at a fold). It marks the prompt
    // consumed and binds nothing: the stamps do that. Its content is the
    // prompt's own text, so it is never mapped.
    if (rec.isReplay === true) {
      this.replaySeen = true;
      const p = this.sent.get(str(rec.uuid));
      // PromptConsumed (IMM-2209) says so once per prompt, a repeated echo
      // aside: Huddle clears the message's queued mark and places a folded
      // message in the stream here.
      if (p && !p.consumed) {
        this.consume(p, events);
        p.echoedIn = this.turn.active ? this.turn.turnId : '';
        // An echo inside a prompted turn is a fold (measured: the CLI takes a
        // message in between tool rounds), and the CLI stamps no assistant
        // frame for it: it is answered by that turn from here, so a query
        // that dies before the result fails it with the turn it joined. One
        // inside a turn of the CLI's own waits for the stamp on the next
        // assistant frame, which splits that turn (bindStamps). The result
        // can still take the fold back: see returnUnlisted.
        if (this.turn.active && this.turn.promptId !== '') {
          this.sent.delete(str(rec.uuid));
          p.byEcho = true;
          this.turn.folded.push(p);
        }
      }
      return events;
    }
    const content = (rec.message as Record<string, unknown> | null)?.content;
    if (!Array.isArray(content)) return events;
    for (const block of content) {
      if (typeof block !== 'object' || block === null) continue;
      const b = block as Record<string, unknown>;
      if (b.type !== 'tool_result') continue;
      const id = str(b.tool_use_id);
      const tool = this.tools.get(id);
      if (!id || !tool || tool.finished) continue;
      tool.finished = true;
      const output = this.redactedText(toolResultText(b.content), MAX_TOOL_IO_BYTES);
      events.push(
        this.agentEvent(tool.agentId, {
          case: 'toolFinished',
          value: {
            toolCallId: id,
            status: b.is_error === true ? ToolStatus.ERRORED : ToolStatus.SUCCEEDED,
            error: '',
            output: output.text,
            outputTruncated: output.truncated,
          },
        }),
      );
    }
    return events;
  }

  private resultMessage(rec: Record<string, unknown>): AgentEvent[] {
    const events: AgentEvent[] = [];
    // Read the totals on every result, so a turn's usage never includes an
    // earlier result's.
    const deltas = this.usageDeltas(rec);
    // The turn this result closes, as it stood before any stamp re-binds it.
    const closing = this.turn.active ? this.turn.turnId : '';
    const interrupted = this.turn.active && this.turn.interrupted;
    // The result names the prompts its turn answered (user_message_uuid and
    // user_message_uuids). A prompt that failed before any assistant message
    // (an API error, say) gets its turn here, so Huddle sees it end and why.
    // A result with no turn open and no stamp of ours opens none: it is a
    // turn nobody sent that made no model call, such as the CLI's answer to
    // a notice it redelivers on resume (IMM-2196).
    this.returnUnlisted(rec);
    this.bindStamps(rec, events, false);
    if (this.turn.active) {
      const turnId = this.turn.turnId;
      this.closeTurn(
        events,
        (structured) => {
          // IMM-2026: a turn the runner marked, whose result says the loop
          // was aborted, ended because of the interrupt even when the result
          // is success-shaped. An unmarked turn is never relabelled: its
          // abort was not ours.
          if (interrupted && ABORTED_TERMINAL_REASONS.has(str(rec.terminal_reason))) {
            return { success: false, error: TURN_INTERRUPTED_REASON, failure: TurnFailure.TURN_INTERRUPTED };
          }
          const outcome = structured ? this.structuredOutcome(rec) : { success: rec.is_error !== true, error: rec.is_error === true ? this.redact(resultError(rec)) : '' };
          // IMM-2026: a turn the runner interrupted that did not succeed
          // ended because of the interrupt, whatever error the CLI gave it.
          if (interrupted && !outcome.success) return { success: false, error: TURN_INTERRUPTED_REASON, failure: TurnFailure.TURN_INTERRUPTED };
          return outcome;
        },
        () => deltas.map((d) => this.usageEvent(turnId, d.model, d.totals)),
      );
    }
    // IMM-2455: the result of a CompactContext's /compact, which runs no
    // turn: its usage (the compaction's model call) goes with no turn id,
    // and the compaction is settled; with neither a PostCompact nor a
    // failed status before it, the CLI did not compact, and an error
    // result says why.
    if (this.compaction && closing === '' && !this.turn.active) {
      for (const d of deltas) events.push(this.usageEvent('', d.model, d.totals));
      events.push(...this.compactSettled(rec.is_error === true ? resultError(rec) || COMPACT_NOT_DONE_REASON : COMPACT_NOT_DONE_REASON));
    }
    // A prompt the CLI consumed before this result and that no stamp named
    // was answered by a turn that does not say so (a zeroed result, or a CLI
    // that does not stamp): it fails rather than waiting for good.
    // One echoed while the closing turn ran, that the result does not name,
    // may be the CLI's next turn's (see SentPrompt.echoedIn): it waits for
    // one more result (turn ids are unique, so only this one spares it).
    for (const [uuid, p] of [...this.sent]) {
      if (!p.consumed) continue;
      if (closing !== '' && p.echoedIn === closing) continue;
      this.sent.delete(uuid);
      events.push(...this.failPrompt(p.promptId, p.structured, MISSING_STAMP_REASON));
    }
    // A CLI that neither stamps nor echoes (IMM-2205): the turn that just
    // closed may have answered a prompt still waiting here, and nothing will
    // ever say so. It fails only when all of these hold, so a healthy CLI
    // never trips it:
    // - no echo yet this session (a CLI that echoes once echoes every
    //   message it takes up, so a later wait is the R1 race, not a wedge);
    // - no task_notification arrived with no turn open since the last
    //   result: a turn the CLI runs on its own after one closes before it
    //   takes up a message sent meanwhile, including on the first prompt of
    //   a fresh query;
    // - the result made a model call or failed: a zero-call success answers
    //   no message.
    // And a prompt sent while the closing turn ran is spared this once
    // (IMM-2209): the CLI may run it after that turn, so that turn's result
    // says nothing about it. The next result that closes without it fails
    // it, so a CLI that neither stamps nor echoes still cannot hold it for
    // good.
    // An error result's own text goes with the failure, so a startup error
    // is not reported only as a CLI that does not echo.
    const notice = this.noticePending;
    this.noticePending = false;
    const zeroCall = rec.num_turns === 0 && rec.is_error !== true;
    if (!this.replaySeen && !notice && !zeroCall) {
      const said = rec.is_error === true ? resultError(rec) : '';
      const reason = said ? `${NO_REPLAY_REASON}${NO_REPLAY_SAID}${said}` : NO_REPLAY_REASON;
      for (const [uuid, p] of [...this.sent]) {
        if (closing !== '' && p.sentDuring === closing) continue;
        this.sent.delete(uuid);
        events.push(...this.failPrompt(p.promptId, p.structured, reason));
      }
    }
    return events;
  }

  /**
   * How a structured turn ended (IMM-2192), from its result: success only
   * with a structured_output, which is reported as is. The SDK's
   * error_max_structured_output_retries is STRUCTURED_OUTPUT_RETRIES; any
   * other error is a plain failure; and a success without a value (the agent
   * never called StructuredOutput) is a failure too, never an unstructured
   * success. A value the turn's pattern check refuses (IMM-2195: the SDK saw
   * the schema without its patterns) is STRUCTURED_OUTPUT_INVALID. Only the
   * root agent's result reaches here: a sub-agent's reply is a tool result,
   * not a result message.
   */
  private structuredOutcome(rec: Record<string, unknown>): {
    success: boolean;
    error: string;
    structuredOutput?: Value;
    failure?: TurnFailure;
  } {
    if (rec.subtype === 'error_max_structured_output_retries') {
      const detail = resultError(rec);
      return {
        success: false,
        error: this.redact(detail ? `${STRUCTURED_RETRIES_REASON}: ${detail}` : STRUCTURED_RETRIES_REASON),
        failure: TurnFailure.STRUCTURED_OUTPUT_RETRIES,
      };
    }
    if (rec.is_error === true) return { success: false, error: this.redact(resultError(rec)) };
    if (rec.structured_output === undefined) return { success: false, error: NO_STRUCTURED_OUTPUT_REASON };
    let value: Value;
    try {
      value = fromJson(ValueSchema, rec.structured_output as JsonValue);
    } catch (err) {
      return { success: false, error: this.redact(`The structured reply is not a JSON value: ${String(err)}`) };
    }
    const mismatch = this.turn.check?.(rec.structured_output);
    if (mismatch !== undefined) {
      return { success: false, error: this.redact(mismatch), failure: TurnFailure.STRUCTURED_OUTPUT_INVALID };
    }
    return { success: true, error: '', structuredOutput: value };
  }

  /**
   * The usage of the turn a result ends: one entry per model that the turn
   * used, all sent on the main agent (Capabilities.usage_per_agent is false).
   *
   * The SDK's figures differ in scope and lifetime (sdk.d.ts, SDKResultSuccess,
   * agent-sdk 0.3.322). result.modelUsage holds per-model totals for every
   * call in the query, sub-agents included, and is "Cumulative across turns
   * in streaming-input sessions: each result carries the running total so
   * far". total_cost_usd is cumulative the same way. result.usage is
   * "MAIN AGENT LOOP ONLY ... and is per-turn in streaming-input sessions".
   * So a turn's usage is the growth of modelUsage since the previous result.
   * The totals restart at zero on a mid-session /clear, so a total that went
   * down starts a new baseline. A crash or startup-error result "may carry
   * zeroed values", so an all-zero result sends nothing and keeps the
   * baseline. When modelUsage is absent, result.usage is sent with the
   * growth of total_cost_usd.
   */
  private usageDeltas(rec: Record<string, unknown>): { model: string; totals: UsageTotals }[] {
    const modelUsage = isRecord(rec.modelUsage) ? readModelUsage(rec.modelUsage) : new Map<string, UsageTotals>();
    const totalCost = typeof rec.total_cost_usd === 'number' && Number.isFinite(rec.total_cost_usd) ? Math.max(rec.total_cost_usd, 0) : 0;
    const usage = isRecord(rec.usage) ? rec.usage : null;
    // result.usage: this turn's main loop only, with no cost of its own.
    const mainLoop = (cost: number): UsageTotals => ({
      input: count(usage?.input_tokens),
      output: count(usage?.output_tokens),
      cacheRead: count(usage?.cache_read_input_tokens),
      cacheWrite: count(usage?.cache_creation_input_tokens),
      cost,
    });

    // A zeroed result (a crash, say) leaves the baseline where it was.
    if (modelUsage.size > 0 && [...modelUsage.values()].every(isZeroTotals)) return [];
    if (modelUsage.size === 0 && (usage === null || isZeroTotals(mainLoop(0))) && totalCost === 0) return [];

    const firstAfterResume = this.resumePending;
    this.resumePending = false;
    const prevCost = this.costBaseline;
    const prev = this.usageBaseline;
    this.costBaseline = totalCost;
    this.usageBaseline = modelUsage;

    if (firstAfterResume) {
      // The totals include turns run by earlier containers, which this one
      // never saw, so they cannot be split. result.usage is per-turn but
      // covers the main loop only and carries no cost: send that, under the
      // model only when the session has used just one.
      if (usage === null) return [];
      const model = modelUsage.size === 1 ? [...modelUsage.keys()][0] : '';
      return [{ model, totals: mainLoop(0) }];
    }

    if (modelUsage.size === 0) {
      // No per-model totals: send result.usage, with the growth of
      // total_cost_usd as its cost.
      if (usage === null) return [];
      const cost = totalCost >= prevCost ? totalCost - prevCost : totalCost;
      return [{ model: '', totals: mainLoop(cost) }];
    }

    const reset = [...prev].some(([model, before]) => {
      const now = modelUsage.get(model);
      return !now || now.input < before.input || now.output < before.output ||
        now.cacheRead < before.cacheRead || now.cacheWrite < before.cacheWrite || now.cost < before.cost;
    });
    const out: { model: string; totals: UsageTotals }[] = [];
    for (const [model, now] of modelUsage) {
      const before = (!reset && prev.get(model)) || ZERO_TOTALS;
      const totals: UsageTotals = {
        input: now.input - before.input,
        output: now.output - before.output,
        cacheRead: now.cacheRead - before.cacheRead,
        cacheWrite: now.cacheWrite - before.cacheWrite,
        cost: Math.max(now.cost - before.cost, 0),
      };
      if (!isZeroTotals(totals)) out.push({ model, totals });
    }
    return out;
  }

  private usageEvent(turnId: string, model: string, t: UsageTotals): AgentEvent {
    return this.agentEvent(MAIN_AGENT_ID, {
      case: 'usage',
      value: create(UsageSchema, {
        inputTokens: BigInt(t.input),
        outputTokens: BigInt(t.output),
        cacheReadTokens: BigInt(t.cacheRead),
        cacheWriteTokens: BigInt(t.cacheWrite),
        costUsd: t.cost,
        model,
        turnId,
      }),
    });
  }

  /**
   * Give back to the unbound prompts every prompt folded into the open turn
   * by its echo alone that this result does not list (IMM-2209). A result's
   * user_message_uuids lists every message its turn consumed, folds included
   * (sdk.d.ts), so an echoed prompt it leaves out was taken off the queue for
   * the CLI's next turn, not folded: the next turn's stamp names it. Without
   * the field (an older CLI, a zeroed result) the echo's fold stands.
   */
  private returnUnlisted(rec: Record<string, unknown>): void {
    if (!this.turn.active || !Array.isArray(rec.user_message_uuids)) return;
    const named = new Set([str(rec.user_message_uuid), ...rec.user_message_uuids.filter((u): u is string => typeof u === 'string')]);
    const back = this.turn.folded.filter((f) => f.byEcho && !named.has(f.uuid));
    if (back.length === 0) return;
    this.turn.folded = this.turn.folded.filter((f) => !back.includes(f));
    const rest = [...this.sent];
    this.sent.clear();
    for (const p of back) {
      p.byEcho = false;
      this.sent.set(p.uuid, p);
    }
    for (const [u, p] of rest) this.sent.set(u, p);
  }

  /**
   * Bind main's turn to the prompts a top-level frame names (IMM-2196).
   *
   * The CLI stamps the uuid a prompt was sent with (promptSent) as
   * user_message_uuid on the first top-level assistant message of the turn
   * answering it, echoes it on that turn's result, and lists in
   * user_message_uuids every message the turn consumed, folds included
   * (sdk.d.ts, agent-sdk 0.3.322; measured against the fake API). A turn
   * nobody sent (a task notification, a notice redelivered on resume) has no
   * stamp. So, with names = the frame's uuids that belong to unbound prompts:
   *
   * - no turn open: open one, named after the first prompt in names (the
   *   first ours in user_message_uuids, which is consumption order, so the
   *   first member of a batch; user_message_uuid when that list is absent), or
   *   unprompted when names is empty, but only when open is set (assistant
   *   frames and replays; a result opens a turn only for a prompt it names);
   * - an unprompted turn open and names not empty: a message was folded into
   *   a turn the CLI started on its own. The turn so far is reported as the
   *   unprompted turn it was, completed successfully, and a new turn opens
   *   for the folded prompt, so the reply from the fold on is that prompt's;
   * - a prompted turn open: every prompt in names was folded into it, and is
   *   answered by the same turn (closeTurn).
   *
   * A uuid that is not an unbound prompt's (a repeat stamp, a message
   * someone else sent) binds nothing.
   */
  private bindStamps(rec: Record<string, unknown>, events: AgentEvent[], open: boolean): void {
    const primary = str(rec.user_message_uuid);
    const listed = Array.isArray(rec.user_message_uuids) ? rec.user_message_uuids.filter((u): u is string => typeof u === 'string') : [];
    // user_message_uuids is in consumption order, and a batch of messages
    // sent close together runs as one turn whose user_message_uuid is the
    // LAST member's (sdk.d.ts), so the turn belongs to the first listed.
    const names = [...new Set([...listed, primary])].filter((u) => this.sent.has(u));
    const take = (uuid: string): SentPrompt => {
      const p = this.sent.get(uuid)!;
      this.sent.delete(uuid);
      this.consume(p, events);
      return p;
    };
    if (!this.turn.active) {
      if (names.length === 0) {
        if (open) this.openTurn(events, undefined);
        return;
      }
      this.openTurn(events, take(names[0]!));
      for (const u of names.slice(1)) this.turn.folded.push(take(u));
      return;
    }
    if (names.length === 0) return;
    if (this.turn.promptId === '') {
      this.closeTurn(events, () => ({ success: true, error: '' }), () => [], false);
      this.openTurn(events, take(names[0]!));
      for (const u of names.slice(1)) this.turn.folded.push(take(u));
      return;
    }
    for (const u of names) this.turn.folded.push(take(u));
  }

  /** Open main's turn for prompt, or an unprompted one; the turn must not be open. */
  private openTurn(events: AgentEvent[], prompt: SentPrompt | undefined): void {
    // Only the prompt that asked for it is structured: a turn the SDK starts
    // on its own (a task notification, say) is not, even in a structured query.
    this.turn.structured = prompt?.structured ?? false;
    this.turn.check = prompt?.check;
    this.turn.active = true;
    this.turn.turnId = this.newTurnId();
    this.turn.promptId = prompt?.promptId ?? '';
    this.turn.folded = [];
    this.turn.interrupted = false;
    events.push(this.agentEvent(MAIN_AGENT_ID, { case: 'turnStarted', value: { turnId: this.turn.turnId, promptId: this.turn.promptId } }));
    events.push(this.stateChangedEvent(MAIN_AGENT_ID, AgentState.WORKING, Activity.UNSPECIFIED));
  }

  /**
   * Close the open turn: its TurnCompleted, then one for each prompt folded
   * into it, with the same turn id and outcome and its own prompt id, since
   * the one result answers them all (a fold stays within one query, so one
   * output format), then usage and, unless idle is false, main's IDLE.
   */
  private closeTurn(
    events: AgentEvent[],
    outcome: (structured: boolean) => { success: boolean; error: string; structuredOutput?: Value; failure?: TurnFailure },
    usage: () => AgentEvent[] = () => [],
    idle = true,
  ): void {
    const { turnId, promptId, structured, folded } = this.turn;
    this.turn.active = false;
    this.turn.folded = [];
    const result = outcome(structured);
    for (const id of [promptId, ...folded.map((f) => f.promptId)]) {
      events.push(this.agentEvent(MAIN_AGENT_ID, { case: 'turnCompleted', value: { turnId, promptId: id, ...result } }));
    }
    // Built here, not by the caller, so each event's seq follows the completions'.
    events.push(...usage());
    if (idle) events.push(this.stateChangedEvent(MAIN_AGENT_ID, AgentState.IDLE, Activity.UNSPECIFIED));
  }

  private hookOwner(input: Record<string, unknown>): string {
    const agentId = str(input?.agent_id);
    return agentId && this.agents.has(agentId) ? agentId : MAIN_AGENT_ID;
  }

  /**
   * The model a sub-agent is announced with before its first message: the
   * Agent call's `model` input. 'inherit' is the spawning agent's model;
   * no input is unknown, '' (IMM-2624).
   */
  private requestedModel(toolCallId: string, parentAgentId: string): string {
    const asked = this.tools.get(toolCallId)?.requestedModel ?? '';
    if (asked === 'inherit') return this.agents.get(parentAgentId)?.model ?? '';
    return asked;
  }

  /** Record the model an agent's first assistant message names; AgentModelChanged when it differs. */
  private confirmModel(agentId: string, model: string, synthetic: boolean): AgentEvent[] {
    const record = this.agents.get(agentId);
    // The SDK's synthetic error message names '<synthetic>', not a model.
    if (!record || record.modelConfirmed || synthetic || model === '' || model === '<synthetic>') return [];
    record.modelConfirmed = true;
    if (record.model === model) return [];
    record.model = model;
    return [this.agentEvent(agentId, { case: 'agentModelChanged', value: { model } })];
  }

  /** The agent whose Agent (Task) call produced the message, if any. */
  private ownerOf(parentToolUseId: string): string {
    if (!parentToolUseId) return MAIN_AGENT_ID;
    return this.spawnedBy.get(parentToolUseId) ?? MAIN_AGENT_ID;
  }

  private agentStartedValue(record: AgentRecord) {
    return {
      parentAgentId: record.parentAgentId,
      parentToolCallId: record.parentToolCallId,
      name: record.name,
      model: record.model,
      provider: record.provider,
      background: record.background,
      sessionId: record.sessionId,
    };
  }

  private stateChangedEvent(agentId: string, state: AgentState, activity: Activity, reason = ''): AgentEvent {
    const record = this.agents.get(agentId);
    const effective = state === AgentState.WORKING ? activity : Activity.UNSPECIFIED;
    if (record) {
      record.state = state;
      record.activity = effective;
    }
    return this.agentEvent(agentId, { case: 'stateChanged', value: { state, reason, activity: effective } });
  }

  private redactedPayload(input: Record<string, unknown>, cap: number = MAX_HOOK_PAYLOAD_BYTES): { json: string; truncated: boolean } {
    let json: string;
    try {
      json = JSON.stringify(input) ?? '';
    } catch {
      return { json: '', truncated: false };
    }
    for (const secret of this.secrets) {
      json = json.split(secret).join(REDACTED);
      // A secret holding a quote, backslash or control character appears
      // JSON-escaped in the payload; redact that spelling too.
      const escaped = JSON.stringify(secret).slice(1, -1);
      if (escaped !== secret) json = json.split(escaped).join(REDACTED);
    }
    // Redact first, cut second: a secret straddling the cut is never half kept.
    const bytes = Buffer.byteLength(json, 'utf8');
    if (bytes <= cap) return { json, truncated: false };
    return { json: cutToBytes(json, cap), truncated: true };
  }

  /**
   * ToolStarted.input_summary (IMM-2409): the input's JSON with secrets
   * redacted, then cut to 500 characters. Redacted before the cut, so a
   * secret straddling the cut is never half kept.
   */
  private redactedSummary(input: unknown): string {
    let json: string;
    try {
      json = input === undefined ? '' : (JSON.stringify(input) ?? '');
    } catch {
      return '';
    }
    for (const secret of this.secrets) {
      json = json.split(secret).join(REDACTED);
      const escaped = JSON.stringify(secret).slice(1, -1);
      if (escaped !== secret) json = json.split(escaped).join(REDACTED);
    }
    return cutSummary(json);
  }

  /** Plain text for an event field: secrets redacted, then cut to cap UTF-8 bytes. */
  private redactedText(text: string, cap: number): { text: string; truncated: boolean } {
    let out = text;
    for (const secret of this.secrets) out = out.split(secret).join(REDACTED);
    if (Buffer.byteLength(out, 'utf8') <= cap) return { text: out, truncated: false };
    return { text: cutToBytes(out, cap), truncated: true };
  }

  /**
   * Plain text for an event field: secrets redacted, whitespace collapsed,
   * and cut to MAX_PROVIDER_ERROR_CHARS including the marker.
   */
  private shortText(text: string): string {
    let out = text;
    for (const secret of this.secrets) out = out.split(secret).join(REDACTED);
    out = out.replace(/\s+/g, ' ').trim();
    if (out.length <= MAX_PROVIDER_ERROR_CHARS) return out;
    return out.slice(0, MAX_PROVIDER_ERROR_CHARS - 3) + '...';
  }

  /** Assign the next seq for the agent and build the AgentEvent. */
  private agentEvent(agentId: string, kind: EventKindInit): AgentEvent {
    const seq = this.nextSeq.get(agentId) ?? 1;
    this.nextSeq.set(agentId, seq + 1);
    return create(AgentEventSchema, {
      agentId,
      seq: BigInt(seq),
      at: timestamp(this.now()),
      kind,
    });
  }
}

/** The contract kind of a Claude task_type (sdk.d.ts SDKTaskStartedMessage.task_type). */
function backgroundKind(taskType: string): BackgroundTaskKind {
  switch (taskType) {
    case 'local_bash':
      return BackgroundTaskKind.SHELL;
    case 'monitor':
      return BackgroundTaskKind.MONITOR;
    case 'local_agent':
      return BackgroundTaskKind.AGENT;
    case 'local_workflow':
      return BackgroundTaskKind.WORKFLOW;
    default:
      return BackgroundTaskKind.OTHER;
  }
}

/** Static table: Claude's hook names to contract HookCategory. */
function hookCategory(name: string): HookCategory {
  switch (name) {
    case 'SessionStart':
    case 'SessionEnd':
      return HookCategory.SESSION;
    case 'UserPromptSubmit':
    case 'Stop':
    case 'StopFailure':
      return HookCategory.TURN;
    case 'PreToolUse':
    case 'PostToolUse':
    case 'PostToolUseFailure':
    case 'PostToolBatch':
      return HookCategory.TOOL;
    case 'PermissionRequest':
    case 'PermissionDenied':
      return HookCategory.PERMISSION;
    case 'SubagentStart':
    case 'SubagentStop':
      return HookCategory.SUBAGENT;
    case 'PreCompact':
    case 'PostCompact':
      return HookCategory.COMPACTION;
    case 'TeammateIdle':
      return HookCategory.TASK;
    case 'CwdChanged':
      return HookCategory.WORKSPACE;
    case 'Notification':
      return HookCategory.NOTIFICATION;
    default:
      if (name.startsWith('Worktree')) return HookCategory.WORKSPACE;
      if (name.startsWith('Task')) return HookCategory.TASK;
      return HookCategory.OTHER;
  }
}

/** PreCompact and PostCompact trigger, 'auto' or 'manual', to the contract. */
function compactionTrigger(v: unknown): CompactionTrigger {
  if (v === 'auto') return CompactionTrigger.AUTO;
  if (v === 'manual') return CompactionTrigger.MANUAL;
  return CompactionTrigger.UNSPECIFIED;
}

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null && !Array.isArray(v);
}

const ZERO_TOTALS: UsageTotals = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, cost: 0 };

function isZeroTotals(t: UsageTotals): boolean {
  return t.input === 0 && t.output === 0 && t.cacheRead === 0 && t.cacheWrite === 0 && t.cost === 0;
}

/** result.modelUsage to totals by model, skipping entries that are not objects. */
function readModelUsage(mu: Record<string, unknown>): Map<string, UsageTotals> {
  const out = new Map<string, UsageTotals>();
  for (const [model, v] of Object.entries(mu)) {
    if (!isRecord(v)) continue;
    out.set(model, {
      input: count(v.inputTokens),
      output: count(v.outputTokens),
      cacheRead: count(v.cacheReadInputTokens),
      cacheWrite: count(v.cacheCreationInputTokens),
      cost: typeof v.costUSD === 'number' && Number.isFinite(v.costUSD) ? Math.max(v.costUSD, 0) : 0,
    });
  }
  return out;
}

/**
 * A failed result's reason: result for an SDKResultSuccess that is_error, or
 * the errors list for an SDKResultError, which has no result field.
 */
function resultError(rec: Record<string, unknown>): string {
  const result = str(rec.result);
  if (result) return result;
  return Array.isArray(rec.errors) ? rec.errors.filter((e): e is string => typeof e === 'string').join('; ') : '';
}

function str(v: unknown): string {
  return typeof v === 'string' ? v : '';
}

/** An HTTP status from the SDK, or 0 when it is absent or not one. */
function httpStatus(v: unknown): number {
  return typeof v === 'number' && Number.isInteger(v) && v >= 100 && v <= 599 ? v : 0;
}

/** A non-negative whole count from the SDK, or 0. */
function count(v: unknown): number {
  return typeof v === 'number' && Number.isFinite(v) && v > 0 ? Math.min(Math.floor(v), 0xffffffff) : 0;
}

/**
 * The HTTP status in the text of the SDK's synthetic error message, which
 * starts "API Error: <status> ..." when the provider answered; 0 otherwise.
 */
function apiErrorStatus(text: string): number {
  const m = /API Error:\s*(\d{3})\b/.exec(text);
  return m ? httpStatus(Number(m[1])) : 0;
}

/**
 * A tool_result's content as text (IMM-2409): a string as is; a block array
 * with its text blocks joined by a newline and every other block shown as a
 * marker such as "[image]", in order.
 */
export function toolResultText(content: unknown): string {
  if (typeof content === 'string') return content;
  if (!Array.isArray(content)) return '';
  const parts: string[] = [];
  for (const block of content) {
    if (typeof block !== 'object' || block === null) continue;
    const b = block as Record<string, unknown>;
    if (b.type === 'text') parts.push(str(b.text));
    else if (typeof b.type === 'string' && b.type !== '') parts.push(`[${b.type}]`);
  }
  return parts.join('\n');
}

function cutSummary(json: string): string {
  if (json.length <= MAX_INPUT_SUMMARY_CHARS) return json;
  // At most 500 characters including the marker, so the cap holds.
  return json.slice(0, MAX_INPUT_SUMMARY_CHARS - 3) + '...';
}

function timestamp(date: Date) {
  const ms = date.getTime();
  return {
    seconds: BigInt(Math.floor(ms / 1000)),
    nanos: (ms % 1000) * 1_000_000,
  };
}

/** Cut a string so it is at most n UTF-8 bytes, without splitting a codepoint. */
function cutToBytes(s: string, n: number): string {
  let out = '';
  let bytes = 0;
  for (const ch of s) {
    const size = Buffer.byteLength(ch, 'utf8');
    if (bytes + size > n) break;
    out += ch;
    bytes += size;
  }
  return out;
}