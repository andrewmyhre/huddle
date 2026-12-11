// The Runner owns the session's Claude Agent SDK query: Huddle's prompts are
// pushed into the query's input stream, every registered hook is forwarded to
// the mapper, and every SDK message the query emits is turned into AgentEvents
// on the sink (the hub in production, an array in tests).
//
// A prompt with an output schema (IMM-2192) needs a query started with
// Options.outputFormat, which the SDK fixes when the query starts (the CLI's
// --json-schema flag and the initialize request; no control request changes
// it). So the runner keeps one query per output format: when the next prompt
// asks for a different one, it waits for the open turn to end, closes the
// query, and starts the next one resumed from the same session, which keeps
// the conversation's history, tools and hooks.
//
// A fresh prompt (IMM-2221) runs the same way in a query of its own: started
// under a new session id, not resumed and not saved (Options.persistSession
// false), so its turn sees none of the session's earlier turns. It is a side
// turn: the next prompt that is not fresh goes to a query resumed from the
// session's own id again, so it continues the conversation as it stood before
// the fresh turn, and each fresh prompt gets a query of its own.

import { packagedCli } from './cliPath.js';
import { subscriptionDenyRules } from './subscription.js';
import { READ_DIRS, SESSION_CONTEXT_ENV } from './sessionContext.js';
import { repoPromptLine, repoUsable, type RepoOutcome } from './repoClone.js';
import { volumePromptLine, type VolumeMount } from './volumeMounts.js';
import { randomUUID } from 'node:crypto';
import { closeSync, constants as fsConstants, lstatSync, mkdirSync, openSync, realpathSync, unlinkSync, writeFileSync } from 'node:fs';
import { dirname, join, sep } from 'node:path';
import type {
  CanUseTool,
  McpSdkServerConfigWithInstance,
  HookCallback,
  HookCallbackMatcher,
  HookEvent,
  Options,
  PermissionResult,
  PermissionRuleValue,
  PermissionUpdate,
  SDKMessage,
  SDKUserMessage,
} from '@anthropic-ai/claude-agent-sdk';
import { getSessionMessages, query as defaultQuery } from '@anthropic-ai/claude-agent-sdk';
import type { JsonObject } from '@bufbuild/protobuf';
import {
  PermissionAnswerer,
  PermissionOutcome,
  QuestionOutcome,
  TurnFailure,
  type AgentEvent,
  type PermissionDecision,
  type QuestionAnswer,
} from './gen/huddle/harness/v1/harness_pb.js';
import { MISSING_STAMP_REASON, NO_REPLAY_REASON, type AnsweredQuestion, type AskedQuestion, type Mapper, type OfferedSuggestion } from './mapper.js';
import type { SessionChoice, TranscriptLookup } from './session.js';
import { patternCheck, relaxPatterns } from './patterns.js';
import { createMcpServer, createMcpServers, mcpServerOf, mcpToolOf, type McpBroker, type McpServerEntry } from './mcp.js';
import { profileOf, type Profile } from './profile.js';
import { createGoalServer, SESSION_GOAL_ENV, goalStopHook, GOAL_SERVER, GOAL_TOOL, GOAL_PROPOSE_TOOL, type GoalEnforcer, type GoalSpec } from './goal.js';
import { AGENT_TOOLS, LIST_AGENTS_TOOL, READ_AGENT_TOOL, STOP_AGENT_TOOL, type AgentsBroker } from './agents.js';
import { createDispatchServer, DISPATCH_SERVER, DISPATCH_TOOL, type DispatchBroker } from './dispatch.js';
import { cdInside, cdTarget, splitCompound, startsWithAssignment } from './bashParts.js';

/**
 * The hook names this harness registers, as reported in Hello.capabilities
 * and wired here. This is the set the mapper's HookCategory table and the
 * captured streams cover (see docs/harness-hooks.md); the SDK supports more,
 * and the rest stay unregistered.
 */
export const HOOK_NAMES = [
  'PreToolUse',
  'PostToolUse',
  'PostToolUseFailure',
  'PostToolBatch',
  'Notification',
  'UserPromptSubmit',
  'SessionStart',
  'SessionEnd',
  'Stop',
  'StopFailure',
  'SubagentStart',
  'SubagentStop',
  'PreCompact',
  'PostCompact',
  'PermissionRequest',
  'PermissionDenied',
  // Observe-only hooks Huddle surfaces as rich feedback (IMM-2058). WorktreeCreate
  // and WorktreeRemove are left out on purpose: registering WorktreeCreate
  // replaces the SDK's own worktree creation.
  'CwdChanged',
  'TaskCreated',
  'TaskCompleted',
] as const satisfies readonly HookEvent[];

export type HookName = (typeof HOOK_NAMES)[number];

/**
 * The tools a session may run, by the SDK's own names (IMM-2093): reading,
 * tool and skill discovery, findings, sub-agents (dispatch_agent, never the
 * SDK's in-process Agent: see SDK_SUBAGENT_TOOLS) and planning. The PreToolUse
 * hook allows exactly these, in the main agent and in every sub-agent, and
 * denies everything else, including unknown names and every MCP tool
 * (`mcp__*`). It is an allowlist, not a denylist, so a tool the SDK adds
 * later stays denied until it is listed here. A session may narrow it (see
 * ALLOWED_TOOLS_ENV), never widen it, and Hello reports the session's list as
 * Capabilities.allowed_tools.
 */
export const ALLOWED_TOOLS = [
  'Read',
  'ToolSearch',
  'Skill',
  'ReportFindings',
  DISPATCH_TOOL,
  LIST_AGENTS_TOOL,
  READ_AGENT_TOOL,
  STOP_AGENT_TOOL,
  'TaskStop',
  'EnterPlanMode',
  'ExitPlanMode',
] as const;

/**
 * The SDK's in-process sub-agent tools and their companions (IMM-2655). A
 * sub-agent they start would share this pod's one memory limit, so a heavy
 * child could kill its parent; sub-agents go through dispatch_agent, which
 * runs each in its own pod. They are not in ALLOWED_TOOLS (so the hook
 * denies them) and every query also lists them in Options.disallowedTools,
 * which removes them from the model's context, so the model is not offered
 * a tool it would only be denied. ListAgents and SendMessage act on those
 * in-process agents, which no longer exist. TaskStop stays allowed: it also
 * stops background Bash shells.
 */
export const SDK_SUBAGENT_TOOLS = ['Agent', 'Task', 'ListAgents', 'SendMessage'] as const;

const allowed: ReadonlySet<string> = new Set(ALLOWED_TOOLS);

/** The SDK subprocess variable that turns tool search off when it is 'false'. */
export const TOOL_SEARCH_ENV = 'ENABLE_TOOL_SEARCH';

/** The SDK's retry budget variable (default 10, clamped to 15). */
export const MAX_RETRIES_ENV = 'CLAUDE_CODE_MAX_RETRIES';
/** Retries for a non-Anthropic provider: a template error never succeeds on retry (IMM-2788). */
export const LOCAL_MAX_RETRIES = '2';

/**
 * Whether a provider can take ToolSearch (IMM-2788). ToolSearch answers with
 * a `tool_reference` content block, which only Anthropic's API accepts back:
 * llama.cpp's chat templates raise "Unexpected item type in content" on it,
 * and every retry sends the same history, so the turn fails. Anything but the
 * Anthropic provider runs without tool search: ToolSearch is not offered and
 * ENABLE_TOOL_SEARCH=false makes the SDK load every MCP tool up front.
 */
export function usesToolSearch(provider: string | undefined, toolSearchOff = false): boolean {
  if (toolSearchOff) return false;
  return provider === undefined || provider === '' || provider === 'anthropic';
}

/**
 * Whether a provider can serve WebSearch (IMM-2902). The SDK implements it as
 * a nested API call carrying Anthropic's server-side `web_search_20250305`
 * tool, which an OpenAI-compatible provider has no counterpart for: the call
 * "succeeds" with only framing text and no sources, and the model then reports
 * the web as unreachable. Off Anthropic the tool is not offered (WebFetch runs
 * locally and stays).
 */
export function usesWebSearch(provider: string | undefined): boolean {
  return provider === undefined || provider === '' || provider === 'anthropic';
}

/**
 * Whether the PreToolUse hook lets a tool of this name run: by default
 * ALLOWED_TOOLS, or a session's narrowed set (see selectAllowedTools).
 */
export function isToolAllowed(name: unknown, set: ReadonlySet<string> = allowed): boolean {
  return typeof name === 'string' && set.has(name);
}

/**
 * The reason a tool outside ALLOWED_TOOLS is denied when the session does not
 * hold it for a human decision (IMM-2063, askPermission off): it is not part
 * of this harness's tool set, so the model has no reason to retry it.
 */
export const DENY_REASON = 'Huddle denies tools until permission prompts land (Phase 4c)';

/**
 * The reason an `mcp__*` tool is denied when its server is not one this
 * launch configured (IMM-2676): the server is not registered, so the tool
 * cannot run, and asking a person would offer a choice that does not exist.
 */
export const MCP_NOT_CONFIGURED_REASON = 'This MCP server is not configured for this session; do not retry it';

/**
 * The reason an mcp__ tool of a configured server is denied because the
 * project did not select it (IMM-2870): the tool is not registered, so there
 * is nothing to run and nothing for a person to decide.
 */
export const MCP_TOOL_NOT_SELECTED_REASON = 'This MCP tool is not selected for this project; do not retry it';

/**
 * The reason a tool in ALLOWED_TOOLS is denied because this session's
 * allowlist (ALLOWED_TOOLS_ENV) leaves it out. It says the denial holds for
 * the whole session, so the model has no reason to retry.
 */
export const SESSION_DENY_REASON = 'This session does not allow this tool; do not retry it';

/** The reason given to the model when a person denied a held call without a note (IMM-2063). */
export const PERSON_DENY_REASON = 'A person reviewing this session denied this tool call';

/**
 * The reason a call is denied by a deny rule a person picked for this session
 * from a request's suggestions (IMM-2011).
 */
export const SESSION_RULE_DENY_REASON = 'A rule set for this session denies this tool call; do not retry it';

/** The reason a held call ends when it is cancelled before any decision (IMM-2063). */
export const CANCEL_REASON = 'The tool call was cancelled before anyone decided it';

/**
 * The reason a held call is denied when its decision edited the input into
 * something that is not a JSON object: the edit cannot be applied, and
 * running the original input instead would ignore the edit (IMM-2063).
 */
export const BAD_INPUT_REASON = 'The decision edited the tool input into something that is not a JSON object, so the call was denied';

/**
 * The SDK's question tool (IMM-2015). canUseTool is how the SDK delivers it:
 * the harness sends QuestionAsked, waits for the hub's QuestionAnswer, sends
 * QuestionAnswered and allows the call with the answers in updatedInput
 * (sdk-tools.d.ts, AskUserQuestionInput.answers: question text to answer
 * string, a multiSelect answer comma-separated). It is never sent as a
 * permission request, because allowing it without answers is not a decision
 * a permission prompt can make.
 */
export const QUESTION_TOOL = 'AskUserQuestion';

/**
 * The answer the model is given for "None of these / discuss": no option
 * fits, so the model must not pick one itself, and the conversation goes on
 * in chat. The tool result echoes it as the answer to that question.
 */
export const DISCUSS_ANSWER =
  'None of these. The user wants to discuss this question with you before you continue: do not assume an answer, ask them about it in your reply and wait for their next message.';

/**
 * The answer the model is given for a question nobody answered in time
 * (IMM-2177): the server answers it, with answered_by TIMEOUT, once the held
 * call's timeout passes, so the turn and its provider slot are released. The
 * model must not take it as a choice, and is not told the person wants to
 * discuss it, since nobody said so. It must not ask again this turn, or a
 * model that keeps asking would hold the slot through one timeout after
 * another.
 */
export const TIMEOUT_ANSWER =
  "Nobody answered this question in time, so Huddle closed it without an answer. Do not assume an answer and do not ask this question again this turn: go on without it if you can, otherwise say in your reply what you need to know and wait for the user's next message.";

/** The reason an AskUserQuestion call with no readable questions is denied. */
export const BAD_QUESTION_REASON = 'The question could not be shown: AskUserQuestion needs a non-empty questions list';

/**
 * The tool the SDK adds to a query started with Options.outputFormat
 * (IMM-2192): the root agent calls it once with its structured reply, which
 * the SDK checks against the schema and reports as result.structured_output.
 * It is allowed only in a structured query and only for the root agent.
 */
export const STRUCTURED_OUTPUT_TOOL = 'StructuredOutput';

/** The reason a sub-agent's StructuredOutput call is denied: the structured reply is the root agent's alone. */
export const SUBAGENT_STRUCTURED_REASON = "Only the root agent's final reply is structured; a sub-agent must not call StructuredOutput";

/**
 * The reason a structured turn fails at once when its schema's root is not
 * exactly type "object": the SDK hands the reply over as a tool's input, and
 * the CLI's own lint refuses any other root ("the root schema must declare
 * type: 'object'"), so such a turn could never run.
 */
export const ROOT_NOT_OBJECT_REASON =
  'The output schema\'s root must declare type "object": the SDK returns a structured reply as a tool\'s input, and the API rejects any other root type for a tool input schema';

/**
 * The reason a prompt fails when it needs another output format and the
 * running query stayed busy for the whole swap wait (IMM-2192): replacing the
 * query would kill the sub-agents or held calls it is running, so the prompt
 * fails instead of that work.
 */
export const SWAP_WAIT_REASON =
  'This message could not start: it needs another reply format, and the session stayed busy with work that switching the format would end';

/**
 * The reason a fresh prompt fails when the running query stayed busy for the
 * whole swap wait (IMM-2221): a fresh turn needs a query of its own, and
 * replacing the running one would kill the work it is running.
 */
export const FRESH_WAIT_REASON =
  'This message could not start: it asks for a fresh conversation, and the session stayed busy with work that starting one would end';

/**
 * The reason a prompt that is not fresh fails, after a fresh turn, when the
 * fresh turn's query stayed busy for the whole swap wait (IMM-2221).
 */
export const RETURN_WAIT_REASON =
  "This message could not start: it continues the session's conversation, and the fresh turn before it left work running that going back would end";

/** The StateChanged reason main carries while a fresh prompt waits for the running query to go quiet (IMM-2221). */
export const FRESH_WAITING_REASON = 'Waiting for background work to finish before the next message, which asks for a fresh conversation';

/** The StateChanged reason main carries while a prompt waits to go back to the session's conversation after a fresh turn (IMM-2221). */
export const RETURN_WAITING_REASON = "Waiting for the fresh turn's background work to finish before the next message, which continues the session's conversation";

/** The reason prefix for a fresh turn whose SDK query failed or ended on its own (IMM-2221). */
export const FRESH_QUERY_FAILED_REASON = 'The fresh turn could not run';

/** The reason a sub-agent fails when the SDK query that ran it ends on its own (IMM-2192). */
export const SUBAGENT_QUERY_ENDED_REASON = 'The SDK query running this sub-agent ended before it finished';

/** The reason a turn still open fails when the session's unstructured SDK query ends on its own (IMM-2196). */
export const QUERY_ENDED_REASON = 'The SDK session ended before this turn completed';

/**
 * What the runner reports through onError when a prompt fails with
 * MISSING_STAMP_REASON (IMM-2196): the CLI consumed a message and closed a
 * turn without naming it, from a zeroed result or a CLI that does not stamp.
 */
export const MISSING_STAMP_ERROR =
  'the agent CLI consumed a message and ended a turn without naming it (no user_message_uuid), so the message failed instead of being attributed by order';

/**
 * What the runner reports through onError, once per runner, the first time a
 * prompt fails with NO_REPLAY_REASON (IMM-2205): the CLI closed a turn while
 * a message it never echoed waited, and it has echoed nothing this session,
 * so it neither replays nor stamps. Every later prompt still fails in its
 * own turn rather than queueing behind one that never ends.
 */
export const NO_REPLAY_ERROR =
  'the agent CLI ended a turn without echoing or naming the message it was sent (no --replay-user-messages echo, no user_message_uuid stamp): turns cannot be bound to prompts, so the prompt failed instead of wedging the queue';

/**
 * The CLI flag the runner passes (Options.extraArgs) so the CLI echoes each
 * message it consumes as an SDKUserMessageReplay with the message's uuid
 * (IMM-2196). Measured on 0.3.322 against the fake API: it adds exactly one
 * isReplay user frame per message sent, at the moment the CLI takes the
 * message up, and changes nothing else in the stream.
 */
export const REPLAY_USER_MESSAGES_FLAG = 'replay-user-messages';

/**
 * The reason every message the session was sent and had not finished fails
 * when the session is stopped (IMM-2209): the turn running, the messages
 * folded into it, the ones sent and not yet taken in, and the ones waiting
 * for another reply format.
 */
export const SESSION_STOPPED_REASON = 'The session stopped before this message finished';

/**
 * The prompt a CompactContext sends (IMM-2455). The Agent SDK has no compact
 * method (sdk.d.ts, agent-sdk 0.3.322: Query has interrupt, setModel,
 * getContextUsage and the like, none that compacts); the CLI's /compact
 * slash command is the way, and a prompt dispatches it unless the query sets
 * verbatimPrompts, which only an unattended session does.
 */
export const COMPACT_COMMAND = '/compact';

/** Why a CompactContext is refused (IMM-2455); each is the FINISHED's error. */
export const COMPACT_UNATTENDED_REASON = 'An unattended session takes every prompt as written, so it cannot run /compact';
export const COMPACT_STOPPED_REASON = 'The session is stopping, so nothing can be compacted';
export const COMPACT_RUNNING_REASON = 'Another compaction is running';
export const COMPACT_BUSY_REASON = 'The agent is not idle: a turn is open or a message is queued';
export const COMPACT_SWAPPING_REASON = 'The session is between queries for another reply format; try again when it is idle';
export const COMPACT_FRESH_REASON = 'The running query is a fresh turn of its own, not the session\'s conversation';
export const COMPACT_QUERY_ENDED_REASON = 'The SDK query ended before the compaction did';
export const COMPACT_STOPPED_MID_REASON = 'The session stopped before the compaction finished';
export const COMPACT_TIMEOUT_REASON = 'The agent CLI said nothing about the /compact command for too long';

/**
 * The bound on a CompactContext with no word from the CLI (IMM-2455), after
 * which it is settled as failed and the queue moves on. A /compact is closed
 * by its result or by the CLI going idle again; this only bounds a CLI that
 * sends neither. Long, since a compaction is a model call over the whole
 * context.
 */
export const COMPACT_BOUND_MS = 10 * 60_000;

/** The reason a sub-agent still running fails when the session is stopped (IMM-2192). */
export const SUBAGENT_SESSION_STOPPED_REASON = 'The session stopped before this sub-agent finished';

/** The StateChanged reason main carries while a prompt waits for the running query to go quiet (IMM-2192). */
export const SWAP_WAITING_REASON = 'Waiting for background work to finish before the next message, which needs another reply format';

/**
 * How long a prompt that needs another output format waits for the running
 * query to go quiet, by default: 0, no bound (IMM-2201). The prompt waits
 * for as long as the work it waits on is alive, which the CLI's level
 * signals say (background_tasks_changed, session_state_changed) along with
 * the held calls, and the server times those out
 * (settings.DefaultPermissionTimeout). If the session's unstructured query
 * dies, the waiting prompt fails with QUERY_ENDED_REASON, since nothing is
 * left to send it; if a structured query ends on its own, pump starts a
 * query of the prompt's format instead. HUDDLE_STRUCTURED_SWAP_WAIT_MS sets
 * a bound, as an operator's safety net, and the server's per-provider run
 * cap times a message sent with no turn open too (IMM-2201).
 */
export const DEFAULT_SWAP_WAIT_MS = 0;

/**
 * How long a query that went idle stays "settling" after a background task
 * leaves its set, unless the CLI says running or idle first (IMM-2192).
 * The CLI keeps reporting idle while a background shell or monitor task
 * runs, and when one finishes it reports the set shrinking at once but
 * running only from its loop top, about 30 ms later (measured), when the
 * notification turn that hands main the result starts. A fresh idle after
 * that turn ends the settling; if no turn comes (a task that ends with no
 * notification), the query counts as quiet again after this long. A resumed
 * query starts settling too: it may redeliver an old notice and run a turn
 * of its own before any prompt (measured 222 ms after start), and one with
 * nothing to redeliver says nothing at all.
 */
export const SETTLE_MS = 10_000;

/**
 * The shortest swap wait HUDDLE_STRUCTURED_SWAP_WAIT_MS may set; a smaller
 * value falls back to the default, no bound. It is SETTLE_MS, not less: a resumed
 * query starts settling, so a shorter wait would always run out first and
 * fail the first prompt after a resume that needs another reply format.
 */
export const MIN_SWAP_WAIT_MS = SETTLE_MS;

/** The longest wait setTimeout honours; a larger delay fires at once. */
export const MAX_SWAP_WAIT_MS = 2_147_483_647;

/**
 * The SDK filters system/session_state_changed out of the stream unless
 * this is set (it sets CLAUDE_CODE_SDK_READS_SESSION_STATE, which marks them
 * sdk_host_only). The runner needs 'idle', the CLI's turn-over signal.
 */
export const EMIT_SESSION_STATE_ENV = 'CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS';

/**
 * The CLI env whose JSON object is merged into the body of every Messages
 * API request the CLI makes (IMM-2219). Agent SDK 0.3.322 has no
 * temperature option: sdk.d.ts never says temperature, and the CLI sets the
 * main request's temperature from an internal override no option reaches
 * (`ne.temperatureOverride ?? 1`, sent only for models it believes accept
 * one). It reads this env on each request and spreads it into the body
 * after that temperature, so {"temperature":t} sends t whatever the model.
 * The CLI reads it from its own process env, which the SDK fixes when the
 * query starts, so a prompt with another temperature needs another query,
 * the same swap as another output format.
 */
export const EXTRA_BODY_ENV = 'CLAUDE_CODE_EXTRA_BODY';

/**
 * The EXTRA_BODY_ENV value for a query run at temperature: the value the
 * environment already had, a JSON object, with temperature set in it, so a
 * body the pod configures is kept rather than replaced. A value that is
 * not a JSON object, which the CLI could not use either, is replaced.
 */
export function extraBodyWithTemperature(existing: string | undefined, temperature: number): string {
  let body: Record<string, unknown> = {};
  if (existing !== undefined && existing.trim() !== '') {
    try {
      const parsed: unknown = JSON.parse(existing);
      if (parsed !== null && typeof parsed === 'object' && !Array.isArray(parsed)) body = parsed as Record<string, unknown>;
    } catch {
      // Not JSON: replaced.
    }
  }
  return JSON.stringify({ ...body, temperature });
}

/** The env that bounds the swap wait, in milliseconds (unset: no bound, DEFAULT_SWAP_WAIT_MS). */
export const SWAP_WAIT_ENV = 'HUDDLE_STRUCTURED_SWAP_WAIT_MS';

/** The reason prefix for a structured turn whose SDK query failed, for example a schema the SDK could not compile. */
export const STRUCTURED_QUERY_FAILED_REASON = 'The structured turn could not run';

/**
 * What stops a schema from being used at all, or undefined. Huddle has
 * already checked the schema compiles (in Go); this catches what the SDK can
 * never satisfy. A schema the SDK cannot compile (a regex in Go syntax, say)
 * fails when its query starts, and the turn fails with the SDK's reason.
 */
export function schemaProblem(schema: JsonObject): string | undefined {
  return schema.type === 'object' ? undefined : ROOT_NOT_OBJECT_REASON;
}

/** JSON text with object keys sorted, so two equal schemas give the same text. */
export function canonicalJson(v: unknown): string {
  if (Array.isArray(v)) return `[${v.map(canonicalJson).join(',')}]`;
  if (v !== null && typeof v === 'object') {
    const keys = Object.keys(v).sort();
    return `{${keys.map((k) => `${JSON.stringify(k)}:${canonicalJson((v as Record<string, unknown>)[k])}`).join(',')}}`;
  }
  return JSON.stringify(v) ?? 'null';
}

/**
 * The env that narrows ALLOWED_TOOLS for one session (IMM-2101): a
 * comma-separated list of tool names. Unset means ALLOWED_TOOLS; set (even
 * to the empty string) means ALLOWED_TOOLS intersected with the list, so it
 * can only remove tools, never add one.
 */
export const ALLOWED_TOOLS_ENV = 'HUDDLE_HARNESS_ALLOWED_TOOLS';
// Hold non-allowlisted tools for the human's decision instead of denying them (IMM-2063).
export const ASK_PERMISSION_ENV = 'HUDDLE_ASK_PERMISSION';
// Run the session unattended (IMM-2217): no tools, never ask a person.
export const UNATTENDED_ENV = 'HUDDLE_UNATTENDED';

/**
 * The agent instructions of this launch (IMM-2566): the text Huddle composed
 * from the organization's and the project's settings, with the fixed line
 * about the [From <name>] prefix. The runner appends it to the system prompt
 * (Options.systemPrompt, the claude_code preset with append) and removes it
 * from the SDK's env, so a tool the agent runs does not inherit it.
 */
export const AGENT_INSTRUCTIONS_ENV = 'HUDDLE_AGENT_INSTRUCTIONS';

/**
 * The reason every tool call is denied in an unattended session (IMM-2217):
 * the session runs no tools at all, so the model has no reason to retry.
 */
export const UNATTENDED_DENY_REASON = 'This session is unattended: it runs no tools, so answer from the prompt alone; do not retry';

/** A session's allowlist, as selectAllowedTools parses it. */
export interface ToolSelection {
  /** The tools the session may run: a subset of ALLOWED_TOOLS, in its order. */
  tools: string[];
  /** Requested names outside ALLOWED_TOOLS, which were ignored, in request order. */
  ignored: string[];
}

/**
 * Parse ALLOWED_TOOLS_ENV. undefined is the default list. Names are trimmed,
 * empty entries and repeats dropped, and the result is the intersection with
 * ALLOWED_TOOLS: a name outside it is ignored (and reported in `ignored`),
 * never added. Matching is exact, case included, as the PreToolUse check is.
 */
export function selectAllowedTools(raw: string | undefined): ToolSelection {
  if (raw === undefined) return { tools: [...ALLOWED_TOOLS], ignored: [] };
  const requested = new Set(
    raw
      .split(',')
      .map((s) => s.trim())
      .filter((s) => s.length > 0),
  );
  return {
    tools: ALLOWED_TOOLS.filter((t) => requested.has(t)),
    ignored: [...requested].filter((n) => !allowed.has(n)),
  };
}

/**
 * The slice of the SDK's Query the Runner drives. The real Query satisfies
 * this, and tests can fake it without reaching into SDK internals.
 */
export interface QueryHandle {
  [Symbol.asyncIterator](): AsyncIterator<SDKMessage>;
  interrupt(): Promise<unknown>;
  close(): void;
  /**
   * The SDK's Query.getContextUsage (IMM-2455), read with detail 'summary'
   * (no token-count calls). Optional so a fake without it reads nothing.
   */
  getContextUsage?(opts?: { detail?: 'summary' | 'full' }): Promise<unknown>;
  /**
   * The SDK's Query.setMcpServers (IMM-2773): replaces the query's
   * dynamically added MCP servers; the result has added, removed and errors.
   * Optional so a fake without it applies nothing.
   */
  setMcpServers?(servers: Record<string, McpSdkServerConfigWithInstance>): Promise<unknown>;
}

/** A query() the tests can fake. */
export type QueryFn = (params: {
  prompt: AsyncIterable<SDKUserMessage>;
  options: Options;
}) => QueryHandle;

export interface RunnerOptions {
  /** The working directory the SDK session runs in. */
  cwd: string;
  /** The model to run, or undefined to let the SDK pick its default. */
  model?: string;
  /**
   * The SDK subprocess environment. It REPLACES process.env (sdk.d.ts,
   * Options.env), so main passes a filtered copy; undefined inherits.
   */
  env?: Record<string, string | undefined>;
  /** Where a failed session is reported; main scrubs secrets there. */
  onError?: (err: unknown) => void;
  /**
   * The tools this session may run, from selectAllowedTools; undefined is
   * ALLOWED_TOOLS. It is intersected with ALLOWED_TOOLS again here, so no
   * caller can widen the allowlist.
   */
  allowedTools?: readonly string[];
  /**
   * The provider name (HUDDLE_PROVIDER); undefined or "anthropic" is
   * Anthropic's own API. Any other provider is a gateway to a local or
   * third-party model, and tool search is turned off for it (IMM-2788, see
   * usesToolSearch).
   */
  provider?: string;
  /**
   * Run without tool search whatever the provider (HUDDLE_TOOL_SEARCH=off,
   * IMM-2835): an anthropic_api_key provider with a custom base URL.
   */
  toolSearchOff?: boolean;
  /**
   * The SDK session to run, from chooseSession: resumed (Options.resume) or
   * started under its id (Options.sessionId). Undefined lets the SDK pick.
   */
  session?: SessionChoice;
  /**
   * Hold tools outside ALLOWED_TOOLS for a human decision (IMM-2063)
   * instead of denying them outright. When set, the PreToolUse hook answers
   * 'ask' for them, and the SDK's canUseTool callback (registered only then,
   * with permissionMode 'default') emits PermissionRequested and waits, with
   * no deadline of its own, for the hub's PermissionDecision or the call's
   * abort signal. When unset they are denied with DENY_REASON by the hook,
   * as before. A default tool the session itself excluded is never prompted.
   */
  askPermission?: boolean;
  /**
   * Run the session unattended (IMM-2217, UNATTENDED_ENV): every query is
   * started with no tools (Options.tools []), no MCP server (none passed,
   * and strictMcpConfig ignores every other config), no skills, no sub-agents (no agents, and Agent and
   * Task are gone with the tools), prompts taken as written (verbatimPrompts:
   * no slash commands or @path expansion), and permissions that deny rather
   * than ask (permissionMode 'dontAsk', permissionPrompts 'none', no
   * canUseTool). The PreToolUse hook denies any call that gets through, with
   * UNATTENDED_DENY_REASON, except a structured query's StructuredOutput for
   * the root agent. It overrides allowedTools and askPermission.
   */
  unattended?: boolean;
  /**
   * Where dispatch_agent calls go (IMM-2655). Undefined offers no dispatch
   * tool. An unattended session never gets the tool whatever this is.
   */
  dispatch?: DispatchBroker;
  /** Where list_agents, read_agent and stop_agent calls go (IMM-3097); offered with dispatch_agent. */
  agents?: AgentsBroker;
  /**
   * The session's goal (IMM-3058, goal.ts): a Stop hook holds the agent to it
   * and the goal_report tool ends the hold. Undefined for none. An unattended
   * session and one under a profile have no tools to report with, so they are
   * never held to a goal whatever is passed.
   */
  goal?: GoalEnforcer;
  /**
   * The project's MCP servers for this launch (IMM-2676, mcp.ts). Undefined
   * offers none. Only a session that holds calls for a person (askPermission,
   * attended) uses it, because an MCP tool is asked, never auto-allowed: an
   * unattended session, or one that denies what is not allowlisted, has none.
   */
  mcp?: McpBroker;
  /**
   * The folder of the session's skills, a local plugin (IMM-2879, skills.ts),
   * read when a query starts: the load runs before the first one, and a
   * later query sees the same folder. Undefined for none. Never used by an
   * unattended session, nor when the allowlist leaves Skill out.
   */
  skillsPlugin?: () => string | undefined;
  /**
   * The agent instructions to append to the system prompt (IMM-2566,
   * AGENT_INSTRUCTIONS_ENV). Empty or unset appends nothing. Not a settings
   * file: settingSources stays [], so no hook or apiKeyHelper can come in
   * with it. Read at each launch, so a change applies from the next one.
   */
  instructions?: string;
  /**
   * The launch profile this session runs under (IMM-2883, profile.ts, from
   * HUDDLE_PROFILE); undefined is the default launch. A profile offers the
   * model its own tools (profileTools), may replace the SDK's system prompt
   * (profilePrompt), and gives it no MCP server, no dispatch_agent and no
   * skills.
   */
  profile?: string;
  /** The profile's tools (HUDDLE_PROFILE_TOOLS); undefined is the launch default, [] none. */
  profileTools?: readonly string[];
  /** The profile's system prompt (HUDDLE_PROFILE_PROMPT); empty keeps the default. */
  profilePrompt?: string;
  /**
   * Reads a session's transcript, to decide whether a query that replaces
   * another resumes the session or starts it (IMM-2192); getSessionMessages
   * by default.
   */
  lookupTranscript?: TranscriptLookup;
  /**
   * How long a prompt that needs another output format waits for the
   * running query to be quiet (the CLI reports its session idle, no
   * non-ambient background task is live and no call is held; see
   * busyReason), before it fails with SWAP_WAIT_REASON (IMM-2192). 0 or
   * unset, DEFAULT_SWAP_WAIT_MS, waits with no bound while that work is
   * alive (IMM-2201).
   */
  swapWaitMs?: number;
}

/** One SDK query of the session, run with one output format (IMM-2192). */
interface Segment {
  handle: QueryHandle;
  stream: Stream<SDKUserMessage>;
  /** canonicalJson of the query's output schema; '' for an unstructured query. */
  key: string;
  /** The query's sampling temperature (IMM-2219, EXTRA_BODY_ENV); undefined for the provider's default. */
  temperature: number | undefined;
  /**
   * A query started for one fresh prompt (IMM-2221): a new session, not
   * resumed and not saved. No other prompt is ever pushed into it.
   */
  fresh: boolean;
  /**
   * Prompts pushed into this query whose turns have not completed (IMM-2209:
   * any number, since a prompt of the query's format is pushed as soon as
   * it is the head of the queue, mid-turn included).
   */
  inFlight: number;
  /** Whether any prompt was pushed into this query. */
  sent: boolean;
  /** Set when the runner ends this query itself (a swap or stop()). */
  closing: boolean;
  /** The in-process MCP servers the query has, dispatch included (IMM-2773); setMcpServers replaces them. */
  mcpServers: Record<string, McpSdkServerConfigWithInstance>;
  /** Whether a setMcpServers call on this query has not returned yet. */
  mcpApplying: boolean;
  /** Set, with the reason, when a structured query ended on its own. */
  ended?: string;
  /**
   * The query's session state. Mostly the CLI's, from
   * system/session_state_changed: 'running' while a turn runs, and 'idle'
   * once main's turn, its held-back result and any background sub-agent are
   * done. The CLI also says 'idle' while a background shell or monitor task
   * still runs. The runner writes 'settling' itself, after a background task
   * leaves the set while the query is idle and when a resumed query
   * launches, and sets 'idle' again when SETTLE_MS passes with no word from
   * the CLI. Undefined until either first says.
   */
  state?: string;
  /** The live background tasks, ambient ones left out, from the latest system/background_tasks_changed (REPLACE semantics). */
  tasks: Array<{ type: string }>;
  /** While state is 'settling': the SETTLE_MS bound after which it counts as idle again. */
  settle?: ReturnType<typeof setTimeout>;
  /** What the settling waits for, for busyReason. */
  settleWhy?: string;
  /** Resolves when the query's stream has been read to its end. */
  done: Promise<void>;
}

/**
 * One attachment of a prompt (IMM-2220): its bytes as Huddle fetched them,
 * the media type Huddle settled on, the caller's file name (untrusted) and
 * whether it goes to the model as a content block (inline) or as a file.
 */
export interface PromptAttachment {
  mediaType: string;
  data: Uint8Array;
  name: string;
  inline: boolean;
}

/** The media types an image content block takes (Base64ImageSource.media_type). */
const IMAGE_MEDIA_TYPES: ReadonlySet<string> = new Set(['image/png', 'image/jpeg', 'image/webp', 'image/gif']);
/** The media type a document content block takes as base64 (Base64PDFSource). */
const PDF_MEDIA_TYPE = 'application/pdf' as const;

/**
 * The media types this harness gives the model as content blocks, as its
 * Hello advertises them (Capabilities.inline_media_types).
 */
export const INLINE_MEDIA_TYPES: readonly string[] = [...IMAGE_MEDIA_TYPES, PDF_MEDIA_TYPE];

/** Where attachment files go, under the working directory. */
export const ATTACHMENTS_DIR = 'attachments';

/**
 * The attachments of a wire Prompt (IMM-2220). One marked inline whose type
 * no content block takes is written as a file instead, rather than handed
 * to the CLI, which would fail the whole request.
 */
export function attachmentsFromWire(
  list: ReadonlyArray<{ mediaType: string; data: Uint8Array; name: string; inline: boolean }>,
): PromptAttachment[] {
  return list.map((a) => ({
    mediaType: a.mediaType,
    data: a.data,
    name: a.name,
    inline: a.inline && INLINE_MEDIA_TYPES.includes(a.mediaType),
  }));
}

/**
 * A file name safe to join to a directory: the last segment of name after
 * any / or \, with control characters and anything outside letters,
 * digits, dot, dash, underscore and space replaced by _, no leading dots
 * (so never . or .. or a hidden file), at most 100 characters; fallback
 * when nothing is left.
 */
export function safeFileName(name: string, fallback: string): string {
  const last = name.split(/[/\\]/).pop() ?? '';
  const clean = last
    .replace(/[^A-Za-z0-9._\- ]/g, '_')
    .replace(/^[.\s]+/, '')
    .trim()
    .slice(0, 100);
  return clean === '' || /^_+$/.test(clean) ? fallback : clean;
}

/** A file attachment as written: its path under the working directory. */
export interface WrittenAttachment {
  path: string;
  mediaType: string;
  size: number;
}

/**
 * Make dir, one level, unless it is already a directory, never through a
 * symlink: lstat sees a symlink as itself, so one there (an agent can make
 * one in its working directory, and prompt ids are predictable) is refused
 * rather than followed out of the working directory.
 */
function ensureRealDir(dir: string): void {
  try {
    mkdirSync(dir, { mode: 0o775 });
  } catch (e) {
    if ((e as NodeJS.ErrnoException).code !== 'EEXIST') throw e;
  }
  if (!lstatSync(dir).isDirectory()) {
    throw new Error(`${dir} is not a directory (a symlink or a file there is never written through)`);
  }
}

/** O_NOFOLLOW where the platform has it: Linux, where the harness runs. */
const O_NOFOLLOW = fsConstants.O_NOFOLLOW ?? 0;

/**
 * Write one attachment file at full, a path inside a directory checked to be
 * real. A regular file already there (the same prompt delivered again,
 * after a resume) is replaced; a symlink or anything else there is refused,
 * never followed. The file is created exclusively and with O_NOFOLLOW, so
 * one put there in between makes it fail rather than write through it.
 */
function writeNewFile(full: string, data: Uint8Array): void {
  let st;
  try {
    st = lstatSync(full);
  } catch (e) {
    if ((e as NodeJS.ErrnoException).code !== 'ENOENT') throw e;
  }
  if (st) {
    if (!st.isFile()) throw new Error(`${full} already exists and is not a regular file`);
    unlinkSync(full);
  }
  const fd = openSync(full, fsConstants.O_WRONLY | fsConstants.O_CREAT | fsConstants.O_EXCL | O_NOFOLLOW, 0o664);
  try {
    writeFileSync(fd, data);
  } finally {
    closeSync(fd);
  }
}

/**
 * The names a prompt's files are written under, in order: each sanitised
 * (safeFileName), then made unique within the prompt by a number prefix
 * (2-, 3-, ...) that skips any name already taken, so no two share a path.
 */
export function uniqueFileNames(names: readonly string[]): string[] {
  const used = new Set<string>();
  return names.map((raw, i) => {
    const base = safeFileName(raw, `attachment-${i + 1}`);
    let name = base;
    for (let k = 2; used.has(name); k++) name = `${k}-${base}`;
    used.add(name);
    return name;
  });
}

/**
 * Write a prompt's file attachments (IMM-2220) into cwd at
 * attachments/<promptId>/<name>, the prompt id and each name sanitised
 * (safeFileName) and the names made unique (uniqueFileNames). No symlink is
 * followed: each directory level is made or checked with lstat, the
 * directory's real path must be where it was meant to be, and each file is
 * created with O_NOFOLLOW. Returns them in order, with paths relative to
 * cwd. Throws when one cannot be written, after deleting the ones it
 * wrote before it. The files stay in the working directory after the turn;
 * nothing deletes them.
 */
export function writeAttachmentFiles(cwd: string, promptId: string, atts: readonly PromptAttachment[]): WrittenAttachment[] {
  const files = atts.filter((a) => !a.inline);
  if (files.length === 0) return [];
  const root = realpathSync(cwd);
  const promptDir = safeFileName(promptId, 'prompt');
  const top = join(root, ATTACHMENTS_DIR);
  const dir = join(top, promptDir);
  ensureRealDir(top);
  ensureRealDir(dir);
  if (realpathSync(dir) !== dir) throw new Error('attachment directory escapes the working directory');
  const names = uniqueFileNames(files.map((a) => a.name));
  const written: string[] = [];
  try {
    return files.map((a, i) => {
      const full = join(dir, names[i]);
      if (dirname(full) !== dir) throw new Error('attachment path escapes the working directory');
      writeNewFile(full, a.data);
      written.push(full);
      return { path: join(ATTACHMENTS_DIR, promptDir, names[i]), mediaType: a.mediaType, size: a.data.length };
    });
  } catch (e) {
    // The turn fails unsent, so leave none of its files behind.
    for (const f of written) {
      try {
        unlinkSync(f);
      } catch {
        // Best effort: the error that failed the write is the one to report.
      }
    }
    throw e;
  }
}

/** The note appended to a prompt's text naming its attachment files. */
export function filesNote(files: readonly WrittenAttachment[]): string {
  if (files.length === 0) return '';
  const lines = files.map((f) => `- ${f.path} (${f.mediaType}, ${f.size} bytes)`);
  return `\n\n[Attached files, saved in the working directory:\n${lines.join('\n')}\n]`;
}

/**
 * The user message content for a prompt (IMM-2220): the text alone, as
 * before, when it has no inline attachments; otherwise a text block then
 * one base64 block per inline attachment, in order: an image block for an
 * image, a document block for a PDF (SDKUserMessage.message is a Messages
 * API MessageParam, whose content may be an array of text, image and
 * document blocks).
 */
export function promptContent(text: string, atts: readonly PromptAttachment[]): SDKUserMessage['message']['content'] {
  const inline = atts.filter((a) => a.inline);
  if (inline.length === 0) return text;
  return [
    { type: 'text', text },
    ...inline.map((a) => {
      const data = Buffer.from(a.data).toString('base64');
      if (a.mediaType === PDF_MEDIA_TYPE) {
        return { type: 'document' as const, source: { type: 'base64' as const, media_type: PDF_MEDIA_TYPE, data } };
      }
      return {
        type: 'image' as const,
        source: { type: 'base64' as const, media_type: a.mediaType as 'image/png' | 'image/jpeg' | 'image/webp' | 'image/gif', data },
      };
    }),
  ];
}

/** A prompt waiting for a query with its output format. */
interface QueuedPrompt {
  promptId: string;
  text: string;
  /** Its attachments (IMM-2220); empty for a text-only prompt. */
  attachments: readonly PromptAttachment[];
  schema?: JsonObject;
  key: string;
  /** The turn's sampling temperature (IMM-2219); undefined for the provider's default. */
  temperature?: number;
  /** Run with none of the session's earlier turns, in a query of its own (IMM-2221). */
  fresh: boolean;
  /** Set when the schema can never be satisfied: the turn fails without running. */
  problem?: string;
  /** The reply's check after the SDK's, for a schema with patterns (IMM-2195, patterns.ts). */
  check?: (value: unknown) => string | undefined;
}

/** The decision the hub sends back for a held tool call (IMM-2063). */
export interface PermissionResolution {
  allow: boolean;
  message: string;
  /** The revised tool input, when the decision edits it; run the call with it. */
  updatedInput?: Record<string, unknown>;
  /** The offered suggestions to apply with an allow, by suggestion id. */
  suggestionIds?: string[];
  /**
   * The decision's own audit, echoed in PermissionResolved so Huddle's audit
   * names the decision that took effect (IMM-2011).
   */
  answeredBy?: PermissionAnswerer;
  answerer?: string;
}

/**
 * The runner's form of a wire PermissionDecision. updated_input is a JSON
 * string (the proto has no object type); a value that is not a JSON object
 * fails closed, denying the call with BAD_INPUT_REASON rather than running
 * the original input.
 */
export function decisionFromWire(d: PermissionDecision): PermissionResolution {
  const audit = { answeredBy: d.answeredBy, answerer: d.answerer };
  const out: PermissionResolution = { allow: d.allow, message: d.message, suggestionIds: [...d.suggestionIds], ...audit };
  if (!d.updatedInput) return out;
  let v: unknown;
  try {
    v = JSON.parse(d.updatedInput);
  } catch {
    v = undefined;
  }
  if (!v || typeof v !== 'object' || Array.isArray(v)) return { allow: false, message: BAD_INPUT_REASON, ...audit };
  out.updatedInput = v as Record<string, unknown>;
  return out;
}

/** A person's reply to one question, as the hub sent it (IMM-2015). */
export interface QuestionReplyInput {
  selected: string[];
  custom: string;
  discuss: boolean;
}

/** The answer the hub sends back for a held question (IMM-2015). */
export interface QuestionResolution {
  replies: QuestionReplyInput[];
  answeredBy?: PermissionAnswerer;
  answerer?: string;
}

/** The runner's form of a wire QuestionAnswer. */
export function answerFromWire(a: QuestionAnswer): QuestionResolution {
  return {
    replies: a.replies.map((r) => ({ selected: [...r.selected], custom: r.custom, discuss: r.discuss })),
    answeredBy: a.answeredBy,
    answerer: a.answerer,
  };
}

/**
 * The questions of an AskUserQuestion input, or undefined when it has none
 * the harness can show. Missing text reads as empty, a missing multiSelect
 * as false, and entries that are not objects are dropped.
 */
export function readQuestions(input: Record<string, unknown>): AskedQuestion[] | undefined {
  const raw = input.questions;
  if (!Array.isArray(raw)) return undefined;
  const text = (v: unknown): string => (typeof v === 'string' ? v : '');
  const out: AskedQuestion[] = [];
  for (const q of raw) {
    if (!q || typeof q !== 'object') continue;
    const r = q as Record<string, unknown>;
    const options = Array.isArray(r.options) ? r.options : [];
    out.push({
      question: text(r.question),
      header: text(r.header),
      multiSelect: r.multiSelect === true,
      options: options
        .filter((o): o is Record<string, unknown> => !!o && typeof o === 'object')
        .map((o) => ({ label: text(o.label), description: text(o.description) })),
    });
  }
  return out.length > 0 ? out : undefined;
}

/**
 * How one question is answered, and the text the model gets for it. Picked
 * labels the question does not offer are dropped, repeats too, and a
 * single-select question keeps its first; the labels go in the question's
 * own order, then the custom answer, joined with ", " (the SDK's form for a
 * multiSelect answer). A discuss reply, a missing reply and one left with
 * nothing in it are all "None of these / discuss", DISCUSS_ANSWER, with any
 * custom text as the person's note.
 */
export function answerFor(q: AskedQuestion, r: QuestionReplyInput | undefined): AnsweredQuestion {
  const custom = (r?.custom ?? '').trim();
  const picked = new Set(r?.selected ?? []);
  let selected = q.options.map((o) => o.label).filter((l, i, all) => picked.has(l) && all.indexOf(l) === i);
  if (!q.multiSelect) selected = selected.slice(0, 1);
  if (!r?.discuss && !q.multiSelect && selected.length > 0) {
    // One option or one's own answer: the option wins.
    return { question: q.question, selected, custom: '', discuss: false, answer: selected[0]! };
  }
  if (!r?.discuss && (selected.length > 0 || custom !== '')) {
    const answer = [...selected, ...(custom ? [custom] : [])].join(', ');
    return { question: q.question, selected, custom, discuss: false, answer };
  }
  const answer = custom ? `${DISCUSS_ANSWER} Their note: ${custom}` : DISCUSS_ANSWER;
  return { question: q.question, selected: [], custom, discuss: true, answer };
}

/**
 * How a question nobody answered in time is answered (IMM-2177): no option,
 * no custom text, recorded as discuss (the form of "no answer"), with
 * TIMEOUT_ANSWER as the text the model gets, whatever the replies said.
 */
export function timedOutAnswer(q: AskedQuestion): AnsweredQuestion {
  return { question: q.question, selected: [], custom: '', discuss: true, answer: TIMEOUT_ANSWER };
}

/**
 * The SDK suggestions Huddle offers with a request, by id, and their wire
 * form. Only addRules updates with an allow or deny behavior are offered, and
 * each is rewritten to the session destination: a decision must not write
 * the user's or the project's settings files, and setMode or directory
 * updates would widen what runs without a prompt beyond one rule.
 *
 * The harness, not the SDK, enforces a picked rule (IMM-2011): the PreToolUse
 * hook answers every gated call, and a hook's decision overrides the SDK's
 * own rule check, so a rule handed to the SDK as updatedPermissions alone
 * would never stop a later prompt. So only rules ruleMatchable can enforce
 * are offered; a suggestion with any other rule is left out.
 */
export function offerSuggestions(updates: PermissionUpdate[] | undefined): {
  offered: OfferedSuggestion[];
  byId: Map<string, PermissionUpdate>;
} {
  const offered: OfferedSuggestion[] = [];
  const byId = new Map<string, PermissionUpdate>();
  for (const u of updates ?? []) {
    if (u.type !== 'addRules' || (u.behavior !== 'allow' && u.behavior !== 'deny') || u.rules.length === 0) continue;
    if (!u.rules.every(ruleMatchable)) continue;
    const suggestionId = `s${offered.length}`;
    const rules = u.rules.map((r) => (r.ruleContent ? `${r.toolName}(${r.ruleContent})` : r.toolName)).join(', ');
    // The structured pair is given only for a one-rule suggestion, the only
    // kind Huddle can store as a project rule (IMM-2417).
    const only = u.rules.length === 1 ? u.rules[0] : undefined;
    offered.push({
      suggestionId,
      allow: u.behavior === 'allow',
      rule: `${u.behavior} ${rules} for this session`,
      toolName: only?.toolName ?? '',
      ruleContent: only?.ruleContent ?? '',
    });
    byId.set(suggestionId, { ...u, destination: 'session' });
  }
  return { offered, byId };
}

/**
 * Characters that make a Bash command more than one simple command, or let
 * it run another: separators, pipes, substitutions, redirections, grouping,
 * escapes and newlines. A command containing any never matches a Bash rule
 * with content, so it is prompted again rather than guessed at (IMM-2011).
 */
const SHELL_CONTROL = /[;&|`$<>(){}\\\n\r]/;

/** The most calls the runner remembers having recorded by a project rule at once. */
export const RULE_RECORDED_MAX = 512;

/**
 * Commands that run another command, or code, from their arguments:
 * shells, interpreters and wrappers. A `prefix:*` rule starting with one
 * (`bash:*`, `sh -c:*`, `env:*`, `sudo:*`) would allow every command, so it
 * is never offered (IMM-2011). Matched on the first word's basename, so
 * `/bin/bash` counts too.
 */
export const COMMAND_RUNNERS = new Set([
  'bash', 'sh', 'zsh', 'dash', 'ksh', 'fish', 'env', 'xargs', 'python', 'python2', 'python3', 'node', 'nodejs',
  'deno', 'bun', 'perl', 'ruby', 'php', 'lua', 'eval', 'exec', 'source', '.', 'sudo', 'su', 'doas', 'nohup',
  'time', 'timeout', 'nice', 'ionice', 'command', 'builtin', 'setsid', 'stdbuf', 'chroot', 'watch', 'npx',
  'pnpx', 'busybox', 'find'
]);

/**
 * Whether a Bash prefix rule's first word runs other commands: a shell,
 * interpreter or wrapper, a variable assignment (`FOO=1 bash`) or a quoted
 * word, which the harness cannot read the way the shell would.
 */
function runsOtherCommands(prefix: string): boolean {
  const first = prefix.trim().split(/\s+/)[0] ?? '';
  if (first.includes('=') || /['"]/.test(first)) return true;
  const base = first.slice(first.lastIndexOf('/') + 1).toLowerCase();
  return COMMAND_RUNNERS.has(base) || /^python\d/.test(base);
}

/**
 * Whether a Bash prefix rule names a command and a subcommand (IMM-2012
 * review): at least two words, the second not an option. A one-word prefix
 * such as `git:*`, `npm:*`, `sed:*` or `tar:*` allows nearly everything,
 * since most tools can run another command from their arguments
 * (`git -c alias.x=!id x`, `sed e`, `tar --to-command`, `npm exec`), and so
 * can a prefix whose second word is an option (`git -c:*`). So neither is
 * offered or enforced; `git status:*` is.
 */
function namesSubcommand(prefix: string): boolean {
  const words = prefix.trim().split(/\s+/);
  return words.length >= 2 && !(words[1] ?? '').startsWith('-');
}

/** A rule in the SDK's text form: Bash(npm test:*), or the tool name for a whole-tool rule. */
export function ruleText(rule: PermissionRuleValue): string {
  return rule.ruleContent ? `${rule.toolName}(${rule.ruleContent})` : rule.toolName;
}

const NEVER_RULED: ReadonlySet<string> = new Set([QUESTION_TOOL, ...SDK_SUBAGENT_TOOLS]);

/**
 * Whether the harness can enforce rule (IMM-2011): a whole-tool rule (no
 * content) for any tool (IMM-2904, owner decision 2026-11-30; the server's
 * gate still refuses personal and Huddle Mail MCP tools), a Bash rule naming one exact command or a `prefix:*` command
 * prefix that names a subcommand and does not start with a command runner,
 * or a WebFetch
 * `domain:<host>` rule. Anything else (path globs,
 * other tools' content forms, other wildcards) is not offered.
 */
export function ruleMatchable(rule: PermissionRuleValue): boolean {
  // Never a rule (IMM-2904, mirrored by neverRuled in server/permissionrules.go):
  // a question is for a person to answer, so a rule would run it with no answer;
  // the sub-agent tools are decided by the harness itself; a personal MCP tool
  // and the built-in Huddle servers (mail, github, slack, google) always ask, even if an old stored row says otherwise.
  if (NEVER_RULED.has(rule.toolName) || /^mcp__(my_|huddle_(mail|github|slack|google)__)/.test(rule.toolName)) return false;
  const content = rule.ruleContent;
  if (!content) return true;
  if (rule.toolName === 'Bash') {
    const prefix = content.endsWith(':*');
    const body = prefix ? content.slice(0, -2) : content;
    if (body.trim() === '' || body.includes('*') || SHELL_CONTROL.test(body)) return false;
    return !(prefix && (runsOtherCommands(body) || !namesSubcommand(body)));
  }
  if (rule.toolName === 'WebFetch') return /^domain:[a-z0-9.-]+$/i.test(content);
  return false;
}

/**
 * Whether a call of toolName with input matches rule, by the forms
 * ruleMatchable accepts (IMM-2011). It fails closed: an input it cannot read
 * matches no rule with content.
 */
export function ruleMatches(rule: PermissionRuleValue, toolName: string, input: unknown): boolean {
  if (rule.toolName !== toolName || !ruleMatchable(rule)) return false;
  const content = rule.ruleContent;
  if (!content) return true;
  const field = (name: string): string | undefined => {
    const v = input && typeof input === 'object' ? (input as Record<string, unknown>)[name] : undefined;
    return typeof v === 'string' ? v : undefined;
  };
  if (toolName === 'Bash') {
    const command = field('command')?.trim();
    if (!command || SHELL_CONTROL.test(command)) return false;
    if (content.endsWith(':*')) {
      const prefix = content.slice(0, -2).trim();
      return command === prefix || command.startsWith(prefix + ' ');
    }
    return command === content.trim();
  }
  if (toolName === 'WebFetch') {
    const raw = field('url');
    if (!raw) return false;
    try {
      return new URL(raw).hostname.toLowerCase() === content.slice('domain:'.length).toLowerCase();
    } catch {
      return false;
    }
  }
  return false;
}

/**
 * Whether every part of a compound Bash command is allowed (IMM-2580): each
 * part by one of the rules, by the single-command match above, or as a
 * `cd <path>` that ends inside workdir. Returns the rules that allowed the
 * non-cd parts, in order, or undefined when any part is not allowed. A
 * command with a pipe, substitution, redirect, subshell or background `&`
 * has a part the single-command match refuses, so it is never allowed here.
 * Only rules with content count: a whole-tool rule is not a compound-part
 * rule. denied, when given, vetoes a part (a session deny rule).
 */
export function bashAllowedByRules<R extends PermissionRuleValue>(
  rules: readonly R[],
  command: string,
  workdir: string,
  denied?: (part: string) => boolean,
  callCwd?: string,
): R[] | undefined {
  const parts = splitCompound(command);
  if (parts.length === 0) return undefined;
  const used: R[] = [];
  // The directory the shell is in for THIS call (the hook reports it; the
  // Bash tool's cwd persists across calls), when it is inside workdir. A
  // relative `cd` is judged only from it; without it only absolute ones are.
  let cur: string | undefined;
  try {
    const rootReal = realpathSync(workdir);
    const callReal = callCwd ? realpathSync(callCwd) : undefined;
    if (callReal !== undefined && (callReal === rootReal || callReal.startsWith(rootReal.endsWith(sep) ? rootReal : rootReal + sep))) cur = callReal;
  } catch {
    cur = undefined;
  }
  for (const part of parts) {
    if (denied?.(part)) return undefined;
    if (startsWithAssignment(part)) return undefined;
    const arg = cdTarget(part);
    if (arg !== undefined) {
      const next = cdInside(workdir, cur, arg);
      if (next === undefined) return undefined;
      cur = next;
      continue;
    }
    const rule = rules.find((r) => r.ruleContent && ruleMatches(r, 'Bash', { command: part }));
    if (!rule) return undefined;
    used.push(rule);
  }
  return used;
}

/**
 * A prompt's options (Runner.prompt), one field per Prompt field that is not
 * the id or the text. Each is optional, and leaving it out is the plain
 * case: unstructured, the provider's default temperature, not fresh.
 */
/**
 * The CLI's env switch for auto-memory; a fresh query sets it to 1
 * (IMM-2221), with Options.settings.autoMemoryEnabled false.
 */
export const DISABLE_AUTO_MEMORY_ENV = 'CLAUDE_CODE_DISABLE_AUTO_MEMORY';

export type PromptOptions = {
  /** Asks for a structured reply (IMM-2192). */
  outputSchema?: JsonObject;
  /** The turn's sampling temperature (IMM-2219). */
  temperature?: number;
  /** Runs the turn with none of the session's earlier turns (IMM-2221). */
  fresh?: boolean;
  /** The prompt's attachments (IMM-2220), in order. */
  attachments?: readonly PromptAttachment[];
};

/** A rule a person picked for this session, with its behavior (IMM-2011). */
interface SessionRule {
  allow: boolean;
  rule: PermissionRuleValue;
}

export class Runner {
  private readonly mapper: Mapper;
  private readonly opts: RunnerOptions;
  private readonly emit: (ev: AgentEvent) => void;
  private readonly queryFn: QueryFn;
  private readonly allowed: ReadonlySet<string>;
  /** The running query; replaced when the output format changes. */
  private live: Segment | undefined;
  /** The query whose background tasks the mapper last reported (IMM-2926); its end clears them. */
  private bgSeg: Segment | undefined;
  /** Prompts not yet pushed into a query, in arrival order. */
  private readonly queue: QueuedPrompt[] = [];
  /** Set while one query is being replaced by the next. */
  private swapping: Promise<void> | null = null;
  /** The bound on the head prompt's wait for the running query to go quiet, while it waits. */
  private swapWait: { promptId: string; timer?: ReturnType<typeof setTimeout> } | undefined;
  private sessionDone: Promise<void> = Promise.resolve();
  private endSession: () => void = () => undefined;
  private sessionEnded = false;
  /**
   * A turn of the session's own conversation (not a fresh one) has completed
   * in this process, so the session has a transcript.
   */
  private ranTurn = false;
  /**
   * The SDK session id of the session's own conversation, when Huddle chose
   * none (no HUDDLE_SESSION_ID): read from the stream before the runner
   * first leaves that conversation's query, since a fresh query's frames
   * name another id (IMM-2221).
   */
  private mainSessionId = '';
  /** NO_REPLAY_ERROR has gone to onError (IMM-2205); it is reported once. */
  private reportedNoReplay = false;
  private started = false;
  private stopped = false;
  /**
   * A person cut the running turn short (interruptTurn, which Cancel turn and
   * Send now also use) and its Stop has not come yet: the goal hook must let
   * that stop through (IMM-3058). Cleared by the hook that lets it through, and
   * by a prompt that arrives with no turn open.
   */
  private interrupted = false;
  /**
   * Tool calls held for a human decision (IMM-2063), by request id: each
   * settles its canUseTool wait, with undefined for a cancel.
   */
  private readonly pendingPermissions = new Map<string, (d: PermissionResolution | undefined) => void>();
  /**
   * Questions held for an answer (IMM-2015), by request id: each settles its
   * canUseTool wait, with undefined for a cancel.
   */
  private readonly pendingQuestions = new Map<string, (a: QuestionResolution | undefined) => void>();
  /**
   * The rules people picked from requests' suggestions, in the order they
   * were picked (IMM-2011). The PreToolUse hook and canUseTool apply them
   * before asking: a matching deny rule denies, else a matching allow rule
   * runs the call without a prompt.
   */
  private readonly sessionRules: SessionRule[] = [];
  /**
   * The project's always-allow rules (IMM-2417), the whole list as Huddle
   * last sent it. It is replaced, never merged, so a rule deleted in Huddle
   * stops matching with the next message. It is kept apart from
   * sessionRules, which a person picked in this session and a replace must
   * not drop. Allow rules only; the matcher is the same fail-closed one.
   */
  private projectRules: Array<PermissionRuleValue & { tier?: string }> = [];
  /**
   * Calls the PreToolUse hook has recorded as allowed by a project rule and
   * canUseTool has not yet repeated the check for, by tool use id (or, when
   * the SDK gave none, by agent, tool and input). canUseTool removes its
   * entry, and the set holds at most RULE_RECORDED_MAX, oldest dropped
   * first, so it cannot grow with a long session.
   */
  private readonly ruleRecorded = new Set<string>();
  /**
   * The CompactContext whose /compact is running (IMM-2455): its query, the
   * CLI's state when it was sent, and the bound. pump sends no prompt while
   * it runs, so the CLI takes nothing in during the compaction and the
   * mapper's turn binding never meets it.
   */
  private compacting: { requestId: string; seg: Segment; sawRunning: boolean; timer?: ReturnType<typeof setTimeout> } | undefined;

  constructor(
    mapper: Mapper,
    opts: RunnerOptions,
    emit: (ev: AgentEvent) => void,
    queryFn: QueryFn = defaultQuery,
  ) {
    this.mapper = mapper;
    this.opts = opts;
    this.emit = emit;
    this.queryFn = queryFn;
    const requested = new Set(opts.unattended ? [] : (opts.allowedTools ?? ALLOWED_TOOLS));
    this.profile = profileOf(opts.profile, opts.profileTools, opts.profilePrompt);
    // A profile only narrows (IMM-2883): the allowlist is intersected with
    // the profile's tools, so a coder child keeps Read and nothing else of
    // the default list (no ToolSearch, Skill, dispatch_agent or plan tools).
    const profileTools = this.profile?.tools ? new Set<string>(this.profile.tools) : undefined;
    const goalOn = opts.goal !== undefined && !opts.unattended && this.profile === undefined;
    this.goal = goalOn ? opts.goal : undefined;
    this.allowed = new Set(
      [...ALLOWED_TOOLS.filter((t) => requested.has(t) && (profileTools === undefined || profileTools.has(t)) && (!this.profile || (t !== DISPATCH_TOOL && !AGENT_TOOLS.includes(t))) && (t !== 'ToolSearch' || usesToolSearch(opts.provider, opts.toolSearchOff))), ...(goalOn ? [GOAL_TOOL, GOAL_PROPOSE_TOOL] : [])],
    );
  }

  /** The launch profile this session runs under, if any (RunnerOptions.profile). */
  private readonly profile: Profile | undefined;

  /**
   * The MCP servers this session offers (IMM-2676), or undefined for none:
   * only an attended session that holds calls for a person has them.
   */
  private mcp(): McpBroker | undefined {
    // A profile offers no MCP server (IMM-2883).
    if (this.profile) return undefined;
    return this.opts.mcp && this.opts.mcp.servers.length > 0 && this.holdsCalls() ? this.opts.mcp : undefined;
  }

  /** The goal enforcer, when this session is held to goals (IMM-3058). */
  private readonly goal: GoalEnforcer | undefined;

  /** Whether this session honours SessionGoal pushes (Capabilities.session_goal). */
  goalEnforced(): boolean {
    return this.goal !== undefined;
  }

  /** The session's goal as it is now (IMM-3058); undefined clears it. Takes effect at the next stop, mid-run included. */
  setGoal(spec: GoalSpec | undefined): void {
    this.goal?.set(spec);
  }

  /** Whether this session takes McpServers pushes (IMM-2773): attended, with a broker. */
  liveMcpServers(): boolean {
    return this.opts.mcp !== undefined && this.holdsCalls();
  }

  /**
   * The session's whole MCP server list (IMM-2773), replacing the one before.
   * The broker takes it at once, so a removed server's calls are refused from
   * now on (the PreToolUse hook and canUseTool read the broker). The running
   * query's server set follows only between turns: while a turn is open the
   * change waits, and the next pump applies the newest list. The tool lists
   * refresh at once, though (IMM-2775): every kept server drops its cached
   * tools/list and sends tools/list_changed, turn open or not. Every later query starts with
   * the new list. Allow rules are the runner's own (setProjectRules), matched
   * by tool name before the SDK is asked, so they need no change here.
   */
  setMcpServers(entries: readonly McpServerEntry[]): void {
    // A profile offers no MCP server, whatever the server pushes (IMM-2883).
    if (!this.opts.mcp || this.profile || !this.holdsCalls()) return;
    this.opts.mcp.setServers(entries);
    // Servers the query already has may list different tools now (IMM-2775).
    this.opts.mcp.refreshTools();
    this.applyMcpServers();
  }

  /**
   * Make the live query's MCP servers match the broker's, if the query is
   * between turns. Servers the query already has keep their instance (their
   * tool list is dropped and re-sent by refreshTools on the push, not here);
   * only added names get a new one. At most one call is
   * outstanding per query; a change that lands meanwhile is applied when it
   * returns.
   */
  private applyMcpServers(): void {
    const broker = this.opts.mcp;
    const seg = this.live;
    // A profile offers no MCP server, whatever broker it was handed (IMM-2883).
    if (!broker || this.profile || !seg || seg.closing || seg.ended !== undefined || this.swapping || this.stopped) return;
    if (seg.mcpApplying || seg.inFlight > 0 || this.mapper.turnOpen()) return;
    const want = this.holdsCalls() ? broker.servers : [];
    const have = Object.keys(seg.mcpServers).filter((n) => n !== DISPATCH_SERVER && n !== GOAL_SERVER);
    if (want.length === have.length && want.every((n) => have.includes(n))) return;
    const set = seg.handle.setMcpServers;
    if (!set) return;
    const next: Record<string, McpSdkServerConfigWithInstance> = {};
    const dispatch = seg.mcpServers[DISPATCH_SERVER];
    if (dispatch) next[DISPATCH_SERVER] = dispatch;
    const goalServer = seg.mcpServers[GOAL_SERVER];
    if (goalServer) next[GOAL_SERVER] = goalServer;
    for (const name of want) next[name] = seg.mcpServers[name] ?? createMcpServer(broker, name);
    const previous = seg.mcpServers;
    seg.mcpServers = next;
    seg.mcpApplying = true;
    // A failure leaves the record at what the query really has, so the next
    // pump sees the difference and tries again; it does not retry at once.
    const done = (err?: unknown, failed?: string[]): void => {
      seg.mcpApplying = false;
      if (err !== undefined) {
        this.opts.onError?.(err);
        if (failed === undefined) seg.mcpServers = previous;
        else for (const n of failed) delete seg.mcpServers[n];
      }
      // Prompts held while the call ran go now; a failure waits for the next pump to retry.
      this.pump(err !== undefined);
    };
    set.call(seg.handle, next).then(
      (res) => {
        // Names only: the SDK's error texts are not passed on.
        const errors = Object.keys((res as { errors?: Record<string, string> } | undefined)?.errors ?? {});
        done(errors.length > 0 ? new Error(`setMcpServers: could not connect: ${errors.join(', ')}`) : undefined, errors);
      },
      (err: unknown) => done(err),
    );
  }

  /** The tools this session lets run: a subset of ALLOWED_TOOLS, in its order. */
  allowedTools(): string[] {
    return ALLOWED_TOOLS.filter((t) => this.allowed.has(t));
  }

  /** Whether this session runs unattended (IMM-2217): no tools, nobody asked. */
  unattended(): boolean {
    return this.opts.unattended === true;
  }

  /**
   * Whether this session holds calls for a person's decision (IMM-2063),
   * and so asks questions too (IMM-2015): askPermission, unless the session
   * is unattended, which asks nobody.
   */
  holdsCalls(): boolean {
    return this.opts.askPermission === true && !this.unattended();
  }

  /**
   * Start the SDK query. The input stream stays open until stop(). The
   * returned promise resolves when the session ends, by stop() or on its
   * own; it never rejects (a failure goes to opts.onError).
   */
  start(): Promise<void> {
    if (this.started) throw new Error('runner: start() called twice');
    if (this.stopped) throw new Error('runner: start() after stop()');
    this.started = true;
    this.sessionDone = new Promise((resolve) => (this.endSession = resolve));
    this.live = this.launch('', undefined, this.opts.session);
    return this.sessionDone;
  }

  /**
   * Send one Huddle prompt to the SDK, remembering its id first so the
   * answering turn is named after it. Everything but the id and the text
   * comes in opts (PromptOptions), one named field per Prompt field, so a
   * new field cannot be dropped by a caller that passes them by position.
   * outputSchema asks for a structured
   * reply (IMM-2192): the turn runs in a query started with that output
   * format, and its TurnCompleted carries the SDK's structured_output.
   * Prompts go in arrival order. One with the running query's format is
   * pushed at once, mid-turn included, so the CLI may fold it into the turn
   * running (as the Claude CLI does with a message typed while it works) or
   * run it as the next turn (IMM-2209). A prompt whose format differs waits
   * for every prompt sent before it to finish and for the query to be quiet:
   * the CLI reports idle, no background task is live and no call is held
   * (see busyReason). It waits for as long as that work is alive, or at
   * most swapWaitMs when one is set, then fails with SWAP_WAIT_REASON.
   * Prompts behind it wait with it, to keep the order.
   * temperature (IMM-2219) is the turn's sampling temperature, undefined
   * for the provider's default. It too is fixed when a query starts, so it
   * is part of the format: a prompt with another temperature is never
   * pushed into the running query, mid-turn or not, and waits and swaps the
   * same way.
   *
   * fresh (IMM-2221) runs the prompt's turn with none of the session's
   * earlier turns, in a query of its own (see the file comment). It waits as
   * a prompt of another format does, so it is never folded into a running
   * turn, and so does the next prompt that is not fresh, which goes back to
   * the session's own conversation.
   *
   * A prompt with attachments (IMM-2220) is never folded: it waits until
   * every prompt sent before it has finished and no turn is open, then
   * starts a turn of its own; prompts behind it wait with it. Its file
   * attachments are written into the working directory here, and named in a
   * note appended to its text; one that cannot be written fails its turn
   * without running.
   */
  prompt(promptId: string, text: string, opts: PromptOptions = {}): void {
    if (!this.started) throw new Error('runner: prompt() before start()');
    if (this.stopped) throw new Error('runner: prompt() after stop()');
    const { outputSchema, temperature, fresh = false, attachments = [] } = opts;
    if (!this.mapper.turnOpen()) this.interrupted = false;
    const q: QueuedPrompt = { promptId, text, key: '', temperature, fresh, attachments };
    let fileProblem: string | undefined;
    try {
      q.text += filesNote(writeAttachmentFiles(this.opts.cwd, promptId, attachments));
    } catch (e) {
      fileProblem = `an attachment could not be written to the working directory: ${e instanceof Error ? e.message : String(e)}`;
    }
    if (outputSchema) {
      q.schema = outputSchema;
      q.key = canonicalJson(outputSchema);
      const pc = patternCheck(outputSchema);
      q.problem = schemaProblem(outputSchema) ?? pc.problem;
      q.check = pc.check;
    }
    q.problem = fileProblem ?? q.problem;
    this.queue.push(q);
    this.pump();
  }

  /**
   * Move the queue on (IMM-2209). Every head prompt of the running query's
   * output format is pushed at once, whether or not a turn is open: the CLI
   * takes a message in between tool rounds and folds it into the turn
   * running, or runs it as the next turn, and the mapper binds either by the
   * CLI's stamps. A query that dies fails every prompt it was sent and had
   * not finished (the mapper's failOpenTurn). A head prompt that needs
   * another output format waits until no prompt is in flight, no turn is
   * open and the running query is quiet (see busyReason: the CLI says idle,
   * no background task is live, no call is held), because replacing the
   * query ends that work, and the format is fixed per query; with a
   * swapWaitMs set, it fails after that long instead (SWAP_WAIT_REASON).
   */
  private pump(skipMcp = false): void {
    // A turn just ended: a held-back MCP change goes in now (IMM-2773).
    if (!skipMcp) this.applyMcpServers();
    if (this.swapping || this.stopped || this.sessionEnded) return;
    // A compaction is running (IMM-2455): prompts wait here until it closes.
    if (this.compacting) return;
    const seg = this.live;
    if (!seg || (seg.closing && seg.ended === undefined)) return;
    // setMcpServers is in flight (IMM-2773): no turn starts, and no query is swapped, until it returns.
    if (seg.mcpApplying) return;
    if (seg.ended !== undefined) {
      // A structured query ended on its own. A head prompt of its format it
      // never received would only start it again, and end it again: fail it.
      const head = this.queue[0];
      // The head is the prompt this query was started for: nothing else can
      // become the head between launch and its send.
      if (head && !seg.sent) {
        this.queue.shift();
        this.failUnsent(head, seg.ended);
      }
      const next = this.queue[0]?.problem === undefined ? this.queue[0] : undefined;
      this.startSwap(next?.key ?? '', next?.schema, next?.temperature, next?.fresh ?? false);
      return;
    }
    while (this.queue.length > 0) {
      const next = this.queue[0]!;
      if (next.problem !== undefined) {
        this.queue.shift();
        this.failUnsent(next, next.problem);
        continue;
      }
      // A fresh prompt needs a query of its own, and a fresh query takes no
      // other prompt (IMM-2221): only the one it was started for, which is
      // the head until it is sent.
      if (next.key === seg.key && next.temperature === seg.temperature && (next.fresh ? seg.fresh && !seg.sent : !seg.fresh)) {
        // Never folded into a turn running (IMM-2220): it waits for its own.
        if (next.attachments.length > 0 && (seg.inFlight > 0 || this.mapper.turnOpen())) break;
        this.queue.shift();
        this.send(seg, next);
        continue;
      }
      if (seg.inFlight > 0 || this.mapper.turnOpen()) break;
      const busy = this.busyReason(seg);
      if (busy === undefined) {
        this.startSwap(next.key, next.schema, next.temperature, next.fresh);
        return;
      }
      this.armSwapWait(next, seg, busy);
      return;
    }
  }

  /**
   * Why replacing seg now would end work, or undefined. It reads the CLI's
   * level signals, not the task_started and task_notification bookends: a
   * finished background task's result reaches main through a notification
   * turn the CLI runs after the bookend, and only 'idle' says that turn is
   * over (measured: closing on the bookend cut that turn short).
   */
  private busyReason(seg: Segment): string | undefined {
    const parts: string[] = [];
    if (seg.tasks.length > 0) parts.push(describeTasks(seg.tasks));
    if (seg.state === 'settling') parts.push(seg.settleWhy ?? 'the agent may still start a turn');
    // A fresh query that was never sent a prompt has run nothing: the CLI
    // says nothing about its state until the first prompt (measured).
    else if ((seg.sent || seg.state !== undefined) && seg.state !== 'idle') parts.push('the agent has not handed its turn over yet');
    if (this.pendingPermissions.size > 0) parts.push(`${this.pendingPermissions.size} tool call(s) wait for a permission decision`);
    if (this.pendingQuestions.size > 0) parts.push(`${this.pendingQuestions.size} question(s) wait for an answer`);
    const dispatching = this.opts.dispatch?.size() ?? 0;
    if (dispatching > 0) parts.push(`${dispatching} sub-agent(s) wait for a result`);
    return parts.length > 0 ? parts.join(', ') : undefined;
  }

  /** Mark seg settling: not quiet until the CLI says idle again, or SETTLE_MS passes with no word. */
  private startSettling(seg: Segment, why: string): void {
    // A newer settling replaces an older one: the older timer sees it is
    // not seg.settle and does nothing. A timer outliving its query only
    // calls pump, which ignores a query that is not live.
    seg.state = 'settling';
    seg.settleWhy = why;
    const timer = setTimeout(() => {
      if (seg.settle !== timer) return;
      seg.settle = undefined;
      if (seg.state === 'settling') seg.state = 'idle';
      this.pump();
    }, SETTLE_MS);
    timer.unref?.();
    seg.settle = timer;
  }

  /**
   * Note the head prompt's wait for a quiet query. Main says it is waiting,
   * in a StateChanged{IDLE} reason, once per prompt. With no swapWaitMs the
   * wait has no bound (IMM-2201): pump moves on when the CLI's signals say
   * the work is over. With one, the prompt fails when it runs out.
   */
  private armSwapWait(next: QueuedPrompt, seg: Segment, busy: string): void {
    const promptId = next.promptId;
    if (this.swapWait?.promptId === promptId) return;
    this.clearSwapWait();
    // Why the head needs a new query: a fresh turn, the way back from one, or another format.
    const [waiting, failing] = next.fresh
      ? [FRESH_WAITING_REASON, FRESH_WAIT_REASON]
      : seg.fresh
        ? [RETURN_WAITING_REASON, RETURN_WAIT_REASON]
        : [SWAP_WAITING_REASON, SWAP_WAIT_REASON];
    for (const ev of this.mapper.mainWaiting(`${waiting}: ${busy}`)) this.emit(ev);
    const ms = Math.min(this.opts.swapWaitMs ?? DEFAULT_SWAP_WAIT_MS, MAX_SWAP_WAIT_MS);
    if (!(ms > 0)) {
      this.swapWait = { promptId };
      return;
    }
    const timer = setTimeout(() => {
      this.swapWait = undefined;
      const head = this.queue[0];
      if (!head || head.promptId !== promptId || this.stopped || this.sessionEnded || !this.live) return;
      const busy = this.busyReason(this.live);
      if (busy === undefined) {
        this.pump();
        return;
      }
      this.queue.shift();
      this.failUnsent(head, `${failing} (waited ${ms} ms: ${busy})`);
      this.pump();
    }, ms);
    timer.unref?.();
    this.swapWait = { promptId, timer };
  }

  private clearSwapWait(): void {
    if (!this.swapWait) return;
    if (this.swapWait.timer) clearTimeout(this.swapWait.timer);
    this.swapWait = undefined;
  }

  /** Fail a prompt that never reached a query: its turn opens and ends at once. */
  private failUnsent(q: QueuedPrompt, reason: string, failure = TurnFailure.UNSPECIFIED): void {
    if (this.swapWait?.promptId === q.promptId) this.clearSwapWait();
    for (const ev of this.mapper.failPrompt(q.promptId, q.key !== '', reason, failure)) this.emit(ev);
  }

  /** Replace the running query, then move the queue on; the one place this.swapping is set. */
  private startSwap(key: string, schema: JsonObject | undefined, temperature: number | undefined, fresh: boolean): void {
    this.clearSwapWait();
    this.swapping = this.swap(key, schema, temperature, fresh).finally(() => {
      this.swapping = null;
      this.pump();
    });
  }

  /**
   * Push one prompt into seg's query with the uuid the mapper gave it
   * (IMM-2196): the CLI stamps that uuid on the turn answering it, which is
   * how the mapper tells that turn from one nobody sent.
   */
  private send(seg: Segment, q: QueuedPrompt): void {
    const uuid = this.mapper.promptSent(q.promptId, q.key !== '', q.check) as SDKUserMessage['uuid'];
    seg.inFlight += 1;
    seg.sent = true;
    seg.stream.push({
      type: 'user',
      message: { role: 'user', content: promptContent(q.text, q.attachments) },
      parent_tool_use_id: null,
      uuid,
    });
  }

  /** Emit the mapper's events for seg, counting the prompts whose turns completed. */
  private emitFor(seg: Segment, events: AgentEvent[]): void {
    for (const ev of events) {
      if (ev.kind.case === 'turnCompleted') {
        // A fresh turn writes no transcript of the session's (IMM-2221).
        if (!seg.fresh) this.ranTurn = true;
        if (ev.kind.value.promptId !== '' && seg.inFlight > 0) seg.inFlight -= 1;
        if (ev.kind.value.error === MISSING_STAMP_REASON) this.opts.onError?.(new Error(MISSING_STAMP_ERROR));
        if (ev.kind.value.error.startsWith(NO_REPLAY_REASON) && !this.reportedNoReplay) {
          // An error result's own text follows the reason (NO_REPLAY_SAID); it goes along.
          // Only the first trip is reported, so a later trip's error text
          // reaches its prompt's TurnCompleted but never onError.
          this.reportedNoReplay = true;
          this.opts.onError?.(new Error(NO_REPLAY_ERROR + ev.kind.value.error.slice(NO_REPLAY_REASON.length)));
        }
      }
      this.emit(ev);
    }
  }

  /** Start one query of the session with the given output format. */
  private launch(key: string, schema: JsonObject | undefined, session: SessionChoice | undefined, temperature?: number, fresh = false): Segment {
    const stream = new Stream<SDKUserMessage>();
    const seg: Segment = { handle: undefined as unknown as QueryHandle, stream, key, temperature, fresh, inFlight: 0, sent: false, closing: false, mcpServers: {}, mcpApplying: false, tasks: [], done: Promise.resolve() };
    try {
      const options = this.options(session, schema, temperature, fresh);
      seg.mcpServers = (options.mcpServers ?? {}) as Record<string, McpSdkServerConfigWithInstance>;
      seg.handle = this.queryFn({ prompt: stream, options });
    } catch (err) {
      seg.handle = failedQuery(err);
    }
    seg.done = this.drain(seg);
    // A resumed CLI can start a turn of its own before any prompt: measured,
    // one redelivered a task's notification 222 ms after it started. One
    // with nothing to redeliver says nothing at all, so this is bounded.
    if (session?.resume) this.startSettling(seg, 'the resumed session may still deliver a notice from before');
    return seg;
  }

  /**
   * Replace the running query with one for key's output format, resumed from
   * the same session (IMM-2192). pump swaps only a quiet query (no turn
   * open, the CLI idle, no background task live, no call held; see
   * busyReason) or one that already ended (drain has then failed its
   * sub-agents and cancelled its held calls), so nothing is left for a swap
   * to kill.
   *
   * A fresh query (IMM-2221) runs a new session id of its own, never
   * resumed; any other query runs the session's own id, so a query after a
   * fresh one resumes the conversation from before it.
   */
  private async swap(key: string, schema: JsonObject | undefined, temperature: number | undefined, fresh: boolean): Promise<void> {
    const old = this.live;
    if (old) {
      // The stream names the session's own id only while its own query runs.
      if (!old.fresh && !this.mainSessionId) this.mainSessionId = this.mapper.sessionId();
      old.closing = true;
      old.stream.close();
      old.handle.close();
      await old.done;
    }
    if (this.stopped) return;
    const session = fresh ? { id: randomUUID(), resume: false } : await this.nextSession();
    if (this.stopped) return;
    this.live = this.launch(key, schema, session, temperature, fresh);
  }

  /**
   * The session the next query runs: resumed when its transcript exists,
   * else started under its id. The id is the one Huddle chose, or the one
   * the SDK picked, read from the stream; with neither the SDK picks again.
   */
  private async nextSession(): Promise<SessionChoice | undefined> {
    const id = this.opts.session?.id || this.mainSessionId;
    if (!id) return undefined;
    const lookup = this.opts.lookupTranscript ?? getSessionMessages;
    try {
      const messages = await lookup(id, { dir: this.opts.cwd });
      return { id, resume: messages.length > 0 };
    } catch (err) {
      this.opts.onError?.(new Error(`could not read the session's transcript: ${String(err)}`));
      return { id, resume: this.ranTurn || this.opts.session?.resume === true };
    }
  }

  /**
   * Nothing can answer a held call or question once its query ends.
   * dispatchCancel: the session lives on (a structured or fresh query ended
   * by itself), so no stop will reach the children its dispatch calls
   * started: withdraw those requests. A stop or the session's end sends none:
   * the server stops a parent's children with it (IMM-2659).
   */
  private cancelHeld(dispatchCancel = false): void {
    for (const settle of [...this.pendingPermissions.values()]) settle(undefined);
    for (const settle of [...this.pendingQuestions.values()]) settle(undefined);
    // A dispatch call dies with its query: its tool result has nowhere to go.
    if (dispatchCancel) this.opts.dispatch?.cancelAll();
    else this.opts.dispatch?.failAll();
    this.opts.agents?.failAll();
    if (dispatchCancel) this.opts.mcp?.cancelAll();
    else this.opts.mcp?.failAll();
  }

  /** End the session once: finish every agent and resolve start()'s promise. */
  private endSessionNow(): void {
    if (this.sessionEnded) return;
    this.sessionEnded = true;
    for (const ev of this.mapper.finishAll()) this.emit(ev);
    this.endSession();
  }

  /**
   * Resolve a held tool call from the hub's PermissionDecision (IMM-2063)
   * and report whether one was held. An unknown id (a duplicate, or a call
   * already cancelled) is dropped: the hub refuses those itself, so one
   * arriving here is a race it lost, not an error.
   */
  resolvePermission(requestId: string, decision: PermissionResolution): boolean {
    const settle = this.pendingPermissions.get(requestId);
    if (!settle) return false;
    // settle removes the entry, so a second decision finds nothing.
    settle(decision);
    this.pump();
    return true;
  }

  /**
   * Resolve a held question from the hub's QuestionAnswer (IMM-2015) and
   * report whether one was held. An unknown id (a duplicate, or a question
   * already cancelled) is dropped, as resolvePermission does.
   */
  resolveQuestion(requestId: string, answer: QuestionResolution): boolean {
    const settle = this.pendingQuestions.get(requestId);
    if (!settle) return false;
    settle(answer);
    this.pump();
    return true;
  }

  /**
   * Interrupt turn turnId and keep the session (InterruptTurn, IMM-2026).
   * Only the turn open right now is interrupted; for any other id (finished,
   * never started, not main's) nothing happens and false is returned. The
   * CLI's Query.interrupt() aborts the turn running; its result then closes
   * the turn as failed (TURN_INTERRUPTED, with every prompt folded into it),
   * and the query stays up for the next prompt. Prompts the CLI was sent and
   * has not taken in are not cancelled (Query.interrupt() has no way to; the
   * CLI keeps them queued, sdk.d.ts interrupt_receipt_v1 still_queued) and
   * prompts waiting here in the queue are untouched: they run in order after
   * the turn, so none is lost and none runs twice.
   *
   * detachChildren (InterruptTurn.detach_children, IMM-3096) is set by a send
   * now: the turn's pending sub-agents keep running and report later. Unset
   * (Cancel turn, and an older server) they are cancelled.
   */
  async interruptTurn(turnId: string, detachChildren = false): Promise<boolean> {
    if (this.stopped || this.sessionEnded) return false;
    const seg = this.live;
    if (!seg || seg.closing || seg.ended !== undefined) return false;
    if (!this.mapper.interruptRequested(turnId)) return false;
    this.interrupted = true;
    // The interrupt aborts the pending dispatch_agent calls. A person's new
    // message (detachChildren, send now) keeps their children running: they
    // are detached. Cancel turn cancels them, as before IMM-3096.
    if (detachChildren) this.opts.dispatch?.beginInterrupt();
    try {
      await seg.handle.interrupt();
    } catch {
      if (detachChildren) this.opts.dispatch?.endInterrupt();
      // The query is gone or refused: the turn is not interrupted, and a
      // dead query fails it through its own end.
      this.mapper.interruptFailed(turnId);
      this.interrupted = false;
      return false;
    }
    // The turn's pending dispatch_agent calls end with it. After a send now
    // their children keep running in the background and report later
    // (IMM-3096); after a Cancel turn the server stops them (IMM-2659).
    if (detachChildren) this.opts.dispatch?.detachAll();
    else this.opts.dispatch?.cancelAll();
    this.opts.mcp?.cancelAll();
    return true;
  }

  /** Whether this session can compact on request (IMM-2455): /compact is a slash command, which an unattended session never dispatches. */
  compacts(): boolean {
    return !this.unattended();
  }

  /**
   * Compact the session's context now (CompactContext, IMM-2455), as a
   * person typing /compact would: the query is sent COMPACT_COMMAND, and the
   * CLI's PreCompact and PostCompact hooks are mapped to Compaction events
   * that carry requestId. Only while the agent is idle: no turn open, no
   * prompt in flight or queued here, and the query quiet (busyReason).
   * Otherwise it is refused with a FINISHED that says why, and nothing is
   * sent. Exactly one FINISHED with requestId is sent either way: see
   * settleCompaction. Prompts that arrive meanwhile wait (pump), and go once
   * the compaction has closed; the context is then read again.
   */
  compactContext(requestId: string): void {
    const refuse = (why: string): void => {
      for (const ev of this.mapper.compactRefused(requestId, why)) this.emit(ev);
    };
    if (!this.started || this.stopped || this.sessionEnded) return refuse(COMPACT_STOPPED_REASON);
    if (!this.compacts()) return refuse(COMPACT_UNATTENDED_REASON);
    if (this.compacting) return refuse(COMPACT_RUNNING_REASON);
    const seg = this.live;
    if (this.swapping || !seg || seg.closing || seg.ended !== undefined) return refuse(COMPACT_SWAPPING_REASON);
    if (seg.fresh) return refuse(COMPACT_FRESH_REASON);
    if (this.queue.length > 0 || seg.inFlight > 0 || this.mapper.turnOpen()) return refuse(COMPACT_BUSY_REASON);
    const busy = this.busyReason(seg);
    if (busy !== undefined) return refuse(`${COMPACT_BUSY_REASON}: ${busy}`);
    this.mapper.compactRequested(requestId);
    const timer = setTimeout(() => this.settleCompaction(seg, COMPACT_TIMEOUT_REASON), COMPACT_BOUND_MS);
    timer.unref?.();
    this.compacting = { requestId, seg, sawRunning: false, timer };
    seg.sent = true;
    // Not a prompt of Huddle's: the mapper does not register its uuid, so
    // its echo binds nothing, and it opens no turn.
    seg.stream.push({
      type: 'user',
      message: { role: 'user', content: COMPACT_COMMAND },
      parent_tool_use_id: null,
      uuid: randomUUID() as SDKUserMessage['uuid'],
    });
  }

  /**
   * Close the running compaction of seg, if any (IMM-2455): the mapper's
   * settled events (a FINISHED with error when none was sent, main IDLE),
   * then the context is read again and the queue moves on. error is the
   * failure when no FINISHED was sent yet.
   */
  private settleCompaction(seg: Segment, error?: string, events?: AgentEvent[]): void {
    const c = this.compacting;
    if (!c || c.seg !== seg) return;
    this.compacting = undefined;
    if (c.timer) clearTimeout(c.timer);
    for (const ev of events ?? this.mapper.compactSettled(error)) this.emit(ev);
    this.readContext(seg);
    this.pump();
  }

  /**
   * Read the context's fill from the query and send it as ContextUsage
   * (IMM-2455), after a turn of the session's conversation closes and after
   * a compaction. Fire and forget: a query that cannot answer (gone, or a
   * fake without getContextUsage) sends nothing. A fresh query's context is
   * not the conversation's, so it is not read.
   */
  private readContext(seg: Segment): void {
    if (seg.fresh || this.stopped || this.sessionEnded || !seg.handle.getContextUsage) return;
    let pending: Promise<unknown>;
    try {
      pending = seg.handle.getContextUsage({ detail: 'summary' });
    } catch {
      return;
    }
    pending.then(
      (r) => {
        if (this.sessionEnded) return;
        for (const ev of this.mapper.contextUsage(r)) this.emit(ev);
      },
      () => undefined,
    );
  }

  /** Stop the session: interrupt the in-flight turn, then end the stream. */
  async stop(): Promise<void> {
    if (this.stopped) return;
    this.stopped = true;
    // A message the CLI takes in while the query winds down gets no
    // PromptConsumed (IMM-2209): Huddle keeps it queued for the next launch.
    this.mapper.stopping();
    this.clearSwapWait();
    // Nothing can answer a held call or question once the session stops.
    this.cancelHeld();
    await this.swapping;
    const live = this.live;
    if (live) {
      const wasClosing = live.closing;
      live.closing = true;
      if (!wasClosing) {
        try {
          await live.handle.interrupt();
        } catch {
          // A session that is already gone is the same outcome.
        }
      }
      live.handle.close();
      live.stream.close();
      await live.done;
    }
    // Every message not finished fails with the reason (IMM-2209): the turn
    // the interrupt did not close, the prompts folded into it or sent and
    // not yet taken in, and the ones waiting for another reply format, each
    // with TurnFailure.STOPPED so Huddle can tell a stop from a failure.
    for (const ev of this.mapper.failOpenTurn(SESSION_STOPPED_REASON, TurnFailure.STOPPED)) this.emit(ev);
    for (const q of this.queue.splice(0)) this.failUnsent(q, SESSION_STOPPED_REASON, TurnFailure.STOPPED);
    // Stopping ends a sub-agent mid-task: that is not finishing cleanly.
    for (const ev of this.mapper.failSubagents(SUBAGENT_SESSION_STOPPED_REASON)) this.emit(ev);
    this.endSessionNow();
  }

  /**
   * The linked repositories' actual clone outcomes (IMM-3051), set before the
   * first query: they add a line to the system prompt and each usable clone to
   * additionalDirectories.
   */
  setRepos(outcomes: readonly RepoOutcome[]): void {
    this.repos = [...outcomes];
  }

  private repos: RepoOutcome[] = [];

  /**
   * The project volumes the pod mounts (IMM-3182), set before the first
   * query: they add a line to the system prompt after the repositories' one.
   */
  setVolumeMounts(mounts: readonly VolumeMount[]): void {
    this.volumeMounts = [...mounts];
  }

  private volumeMounts: VolumeMount[] = [];

  /**
   * What this session's picked rules say about a call: 'deny' when a deny
   * rule matches (deny wins, as the SDK's own rules do), 'allow' when only
   * an allow rule does, undefined when none does.
   */
  /** Replace the project's always-allow rules (IMM-2417). */
  setProjectRules(rules: ReadonlyArray<{ toolName: string; ruleContent: string; tier?: string }>): void {
    // tier (IMM-2907) is where Huddle holds the rule; an older Huddle sends none.
    this.projectRules = rules.map((r) => ({
      toolName: r.toolName,
      ...(r.ruleContent ? { ruleContent: r.ruleContent } : {}),
      ...(r.tier ? { tier: r.tier } : {}),
    }));
  }

  /**
   * The text of the first project rule that allows this call, or undefined.
   * Only a rule the matcher can enforce (ruleMatches) ever matches.
   */
  projectRuleFor(toolName: string, input: unknown, callCwd?: string): string | undefined {
    return this.projectRuleMatch(toolName, input, callCwd)?.text;
  }

  /**
   * projectRuleFor with the tier of each rule that allowed the call
   * (IMM-2907): tier lists each rule's tier once, in order, comma separated,
   * and is empty when none of them came with one.
   */
  projectRuleMatch(toolName: string, input: unknown, callCwd?: string): { text: string; tier: string } | undefined {
    const r = this.projectRules.find((p) => ruleMatches(p, toolName, input));
    if (r) return { text: ruleText(r), tier: r.tier ?? '' };
    // A compound Bash command (IMM-2580) is allowed when every part is, and
    // no part is one a session deny rule names.
    const command = toolName === 'Bash' && input && typeof input === 'object' ? (input as Record<string, unknown>).command : undefined;
    if (typeof command !== 'string') return undefined;
    const used = bashAllowedByRules(this.projectRules, command, this.opts.cwd, (part) => this.sessionRuleFor('Bash', { command: part }) === 'deny', callCwd);
    if (!used) return undefined;
    // One rule can allow several parts: name each once.
    const text = [...new Set(used.map(ruleText))].join(', ');
    if (!text) return undefined;
    return { text, tier: [...new Set(used.map((u) => u.tier).filter((t): t is string => !!t))].join(',') };
  }

  /**
   * Record a call a project rule allowed, once: the hook runs first and
   * canUseTool repeats the check. The hook adds the call's key and canUseTool
   * takes it away, so the pair records once, a later identical call records
   * again, and nothing lingers.
   */
  private recordRuleAllow(
    from: 'hook' | 'canUseTool',
    rule: { text: string; tier: string },
    toolName: string,
    input: Record<string, unknown>,
    toolUseId: string | undefined,
    sdkAgentId: string | undefined,
  ): void {
    const key = toolUseId ? toolUseId : `~${sdkAgentId ?? ''}|${toolName}|${JSON.stringify(input)}`;
    if (from === 'canUseTool' && this.ruleRecorded.delete(key)) return;
    if (from === 'hook') {
      this.ruleRecorded.delete(key);
      this.ruleRecorded.add(key);
      while (this.ruleRecorded.size > RULE_RECORDED_MAX) {
        const oldest = this.ruleRecorded.values().next().value;
        if (oldest === undefined) break;
        this.ruleRecorded.delete(oldest);
      }
    }
    const ask = { requestId: randomUUID(), sdkAgentId, toolName, toolInput: input, toolUseId: toolUseId ?? '', suggestions: [] };
    for (const ev of this.mapper.ruleAllowed(ask, rule.text, rule.tier)) this.emit(ev);
  }

  sessionRuleFor(toolName: string, input: unknown): 'allow' | 'deny' | undefined {
    let verdict: 'allow' | undefined;
    for (const r of this.sessionRules) {
      if (!ruleMatches(r.rule, toolName, input)) continue;
      if (!r.allow) return 'deny';
      verdict = 'allow';
    }
    return verdict;
  }

  private options(session: SessionChoice | undefined, schema?: JsonObject, temperature?: number, fresh = false): Options {
    const structured = schema !== undefined;
    const hooks = {} as Partial<Record<HookEvent, HookCallbackMatcher[]>>;
    for (const name of HOOK_NAMES) hooks[name] = [{ hooks: [this.onHook(name, structured)] }];
    // The goal (IMM-3058): a second Stop matcher, after the observer, that
    // blocks the stop while the goal is being enforced. A utility query (a
    // structured reply, a fresh turn) is not the session's work and is not
    // held to it. It stays registered when no goal is set and then lets every
    // stop through, so a goal that arrives mid-run needs no new query.
    const heldToGoal = this.goal !== undefined && !structured && !fresh;
    if (this.goal && heldToGoal) hooks.Stop = [...(hooks.Stop ?? []), { hooks: [goalStopHook(this.goal, () => {
      const held = this.stopped || this.interrupted;
      this.interrupted = false;
      return held;
    })] }];
    // settingSources []: load no settings files (SDK isolation mode). With it
    // omitted the SDK reads user, project and local settings, and a project's
    // .claude/settings.json can define hooks or an apiKeyHelper that run shell
    // commands, which would bypass the PreToolUse allowlist. The cost is that
    // the project's CLAUDE.md is not loaded (its instructions come from
    // Project settings instead, IMM-2566: systemPrompt append below).
    // agentProgressSummaries: have the SDK generate Progress.summary for
    // sub-agent task_progress events. A summary is a forked model call on the
    // sub-agent's model, made only when its conversation changed, and may lag
    // by up to 5 minutes; without this it is always empty.
    // extraArgs: see REPLAY_USER_MESSAGES_FLAG, the mapper's consumption signal.
    const options: Options = {
      cwd: this.opts.cwd,
      hooks,
      settingSources: [],
      // IMM-2766: the image's agent docs and the launch's session.md, which sit
      // outside the workspace; Read opens them without a prompt.
      additionalDirectories: [...READ_DIRS, ...this.repos.filter(repoUsable).map((o) => o.path)],
      agentProgressSummaries: true,
      // IMM-2636: stream_event message_start is the signal that an agent began
      // a model call (Mapper.streamEvent); nothing else asks for these frames.
      includePartialMessages: true,
      extraArgs: { [REPLAY_USER_MESSAGES_FLAG]: null },
    };
    const packaged = packagedCli();
    if (packaged) options.pathToClaudeCodeExecutable = packaged;
    // The default tools this session leaves out are removed from the model's
    // context too (Options.disallowedTools), so the model is not offered a
    // tool only to be denied it, which local models were seen to retry in a
    // loop. The PreToolUse check stays the enforcement. Tools outside
    // ALLOWED_TOOLS are not listed: the hook denies them, as before.
    // WebSearch (IMM-2902) is outside ALLOWED_TOOLS, but a project rule can
    // allow it, so off Anthropic it is removed from the context as well.
    const removed: string[] = [...SDK_SUBAGENT_TOOLS, ...ALLOWED_TOOLS.filter((t) => !this.allowed.has(t))];
    if (!usesWebSearch(this.opts.provider)) removed.push('WebSearch');
    options.disallowedTools = removed;
    // dispatch_agent (IMM-2655): an in-process MCP server with the one tool,
    // registered at the start of every query. It is passed only when this
    // session may run the tool, so an unattended session (below) and a
    // session whose allowlist leaves it out have none.
    if (this.opts.dispatch && this.allowed.has(DISPATCH_TOOL)) {
      options.mcpServers = { [DISPATCH_SERVER]: createDispatchServer(this.opts.dispatch, this.opts.agents) };
    }
    // The project's MCP servers (IMM-2676): one in-process server per
    // configured name, whose tools are asked like any other tool (the hook
    // and canUseTool below). None for an unattended session.
    const mcp = this.mcp();
    if (mcp) options.mcpServers = { ...options.mcpServers, ...createMcpServers(mcp) };
    if (this.goal && heldToGoal) options.mcpServers = { ...options.mcpServers, [GOAL_SERVER]: createGoalServer(this.goal) };
    if (this.opts.model) options.model = this.opts.model;
    // The SDK's env REPLACES process.env, so the flag joins whichever applies.
    options.env = { ...(this.opts.env ?? process.env), [EMIT_SESSION_STATE_ENV]: '1' };
    // IMM-2788: no tool search off Anthropic; its tool_reference result breaks local chat templates.
    if (!usesToolSearch(this.opts.provider, this.opts.toolSearchOff)) {
      options.env[TOOL_SEARCH_ENV] = 'false';
      // The SDK retries a 500 up to 10 times; a chat template error repeats every time. A pod-set value wins.
      if (!options.env[MAX_RETRIES_ENV]) options.env[MAX_RETRIES_ENV] = LOCAL_MAX_RETRIES;
    }
    // IMM-2219: the turn's temperature, for the turn's main model calls
    // (EXTRA_BODY_ENV). Unset leaves the provider's default, and leaves the
    // variable as the pod set it.
    if (temperature !== undefined) options.env[EXTRA_BODY_ENV] = extraBodyWithTemperature(options.env[EXTRA_BODY_ENV], temperature);
    // IMM-2566: the project's agent instructions go in the system prompt, as
    // text (no CLAUDE.md is read: settingSources is []). Left out of the
    // SDK's env, which a Bash call would inherit and the prompt already has.
    delete options.env[AGENT_INSTRUCTIONS_ENV];
    // The rendered session file is on disk by now; a Bash call need not inherit it.
    delete options.env[SESSION_CONTEXT_ENV];
    delete options.env[SESSION_GOAL_ENV];
    // IMM-3051: where the linked repositories were cloned, from what actually happened.
    // IMM-3182: and the project volumes the pod mounts.
    const appended = [this.opts.instructions, repoPromptLine(this.repos), volumePromptLine(this.volumeMounts)].filter((x) => x).join('\n\n');
    if (appended) options.systemPrompt = { type: 'preset', preset: 'claude_code', append: appended };
    if (this.profile) {
      // IMM-2883: the profile REPLACES the default prompt (a string systemPrompt
      // is the whole prompt; the preset's append is gone with the preset), so
      // the project's instructions follow the profile's text. Tools are named
      // outright, which also drops Skill, ToolSearch, plan mode and task tools
      // from the model's context; no MCP server (this.mcp() is undefined and
      // dispatch is not allowed), strictMcpConfig ignores any other config,
      // and skills [] enables none (omitted is not off).
      if (this.profile.systemPrompt !== '') {
        options.systemPrompt = appended ? `${this.profile.systemPrompt}\n\n${appended}` : this.profile.systemPrompt;
      }
      // mcp__ names name nothing here: a profile launch has no MCP server.
      if (this.profile.tools) options.tools = this.profile.tools.filter((t) => !t.startsWith('mcp__'));
      options.strictMcpConfig = true;
      options.skills = [];
    }

    // The SDK takes one or the other: sessionId with resume needs forkSession.
    if (session?.resume) options.resume = session.id;
    else if (session) options.sessionId = session.id;
    // Huddle has checked the schema already, so it goes to the SDK as is,
    // less its patterns (IMM-2195): the reply is checked against those
    // afterwards, with RE2 (patterns.ts).
    if (schema) options.outputFormat = { type: 'json_schema', schema: relaxPatterns(schema) as Record<string, unknown> };
    // A fresh query's session is never resumed, so it writes no transcript
    // (IMM-2221): thousands of fresh turns leave nothing on the sessions
    // volume. Huddle's own event log still records the turn.
    // Nor does it read or write auto-memory: the SDK keeps that per cwd, not
    // per session, so memories another turn of this workspace saved would
    // reach a turn that is meant to see none of them. Both switches, since
    // settingSources [] loads no settings file to say so: the flag-settings
    // layer (Options.settings, the --settings flag) and the CLI's own env.
    // A session on a subscription denies its file tools the credential store
    // (IMM-2958, subscriptionDenyRules). Bash can still reach it.
    const deny = subscriptionDenyRules(options.env);
    if (deny.length > 0) options.settings = { permissions: { deny } };
    if (fresh) {
      options.persistSession = false;
      options.settings = { ...(options.settings as object | undefined), autoMemoryEnabled: false };
      options.env[DISABLE_AUTO_MEMORY_ENV] = '1';
    }
    // IMM-2879: the session's skills are a local plugin. settingSources [] finds
    // no skill under the config dir (probes/skills-discovery), a plugin it does.
    const skillsPlugin = !this.opts.unattended && this.allowed.has('Skill') ? this.opts.skillsPlugin?.() : undefined;
    if (skillsPlugin) options.plugins = [{ type: 'local', path: skillsPlugin }];
    if (this.opts.unattended) {
      // IMM-2217: nothing to call and nobody to ask. tools [] removes every
      // built-in tool from the model's context (Agent and Task, so no
      // sub-agents, and Skill among them); strictMcpConfig ignores every
      // MCP configuration but mcpServers, which is not passed; skills []
      // enables none (omitted is not "off"); verbatimPrompts sends each
      // prompt with client_composed, so untrusted text cannot dispatch a
      // slash command or expand an @path; dontAsk denies what is not
      // pre-approved and permissionPrompts 'none' denies anything that would
      // prompt, so canUseTool is never registered or called.
      options.tools = [];
      options.strictMcpConfig = true;
      options.skills = [];
      options.verbatimPrompts = true;
      options.permissionMode = 'dontAsk';
      options.permissionPrompts = 'none';
      return options;
    }
    if (this.opts.askPermission) {
      // 'default' keeps every ask on canUseTool: left unset, the SDK may
      // start in auto mode, where a classifier decides instead of a person.
      options.permissionMode = 'default';
      options.canUseTool = this.canUseTool(structured);
    }
    return options;
  }

  /**
   * Whether toolName is an mcp__<server>__<tool> name whose server this
   * launch did not configure (IMM-2676). Anything else, including the
   * allowlisted dispatch tool and a configured server's tools, is false.
   */
  private mcpUnconfigured(toolName: unknown): boolean {
    const server = mcpServerOf(toolName);
    if (server === undefined) return typeof toolName === 'string' && toolName.startsWith('mcp__');
    return !(this.mcp()?.has(server) ?? false);
  }

  /**
   * Whether toolName is a tool of a configured server that the project did
   * not select (IMM-2870). Denied like an unconfigured one: it is not
   * registered either.
   */
  private mcpUnselected(toolName: unknown): boolean {
    const server = mcpServerOf(toolName);
    const tool = mcpToolOf(toolName);
    const broker = this.mcp();
    if (server === undefined || tool === undefined || broker === undefined || !broker.has(server)) return false;
    return !broker.toolSelected(server, tool);
  }

  /** The reason an mcp__ tool is refused outright, or undefined when it is not (IMM-2676, IMM-2870). */
  private mcpRefusal(toolName: unknown): string | undefined {
    if (this.mcpUnconfigured(toolName)) return MCP_NOT_CONFIGURED_REASON;
    if (this.mcpUnselected(toolName)) return MCP_TOOL_NOT_SELECTED_REASON;
    return undefined;
  }

  private onHook(name: HookName, structured: boolean): HookCallback {
    const mapper = this.mapper;
    const emit = this.emit;
    const allowedSet = this.allowed;
    return async (input, toolUseID) => {
      for (const ev of mapper.hook(input as unknown as Record<string, unknown>, toolUseID)) {
        emit(ev);
      }
      if (name !== 'PreToolUse') return {};
      // The CLI may not put the tool use id in the MCP call's _meta, so the
      // hook, which always has it, tells the broker which call carries which
      // prompt (IMM-2655); the dispatch tool reads it back by prompt.
      if ((input as { tool_name?: unknown }).tool_name === DISPATCH_TOOL && this.opts.dispatch) {
        const own = (input as { tool_use_id?: unknown }).tool_use_id;
        const id = typeof own === 'string' && own.length > 0 ? own : toolUseID;
        const prompt = ((input as { tool_input?: unknown }).tool_input as { prompt?: unknown } | undefined)?.prompt;
        if (id && typeof prompt === 'string') this.opts.dispatch.noteToolUse(id, prompt);
      }
      // An allowed tool runs without a prompt: an explicit allow, because the
      // session has no host to answer an ask and an unanswered ask is a
      // denial (sdk.d.ts, SDKPermissionDeniedMessage). The mapper then
      // finishes it from its tool_result as usual.
      const toolName = (input as { tool_name?: unknown }).tool_name;
      // The goal is the session's: only the root agent reports on it (IMM-3058).
      if ((toolName === GOAL_TOOL || toolName === GOAL_PROPOSE_TOOL) && typeof (input as { agent_id?: unknown }).agent_id === 'string' && (input as { agent_id: string }).agent_id !== '') {
        return { hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'deny', permissionDecisionReason: toolName === GOAL_PROPOSE_TOOL ? 'Only the main agent may propose a session goal.' : 'Only the main agent may report on the session goal.' } };
      }
      if (isToolAllowed(toolName, allowedSet)) {
        return { hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'allow' } };
      }
      const own = (input as { tool_use_id?: unknown }).tool_use_id;
      const toolUseId = typeof own === 'string' && own.length > 0 ? own : toolUseID;
      // A structured query's reply tool (IMM-2192): the root agent's to call,
      // never a sub-agent's (hook input agent_id is set only in a sub-agent).
      if (structured && toolName === STRUCTURED_OUTPUT_TOOL) {
        const agentId = (input as { agent_id?: unknown }).agent_id;
        if (typeof agentId !== 'string' || agentId === '') {
          return { hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'allow' } };
        }
        if (toolUseId) {
          for (const ev of mapper.denied(toolUseId, SUBAGENT_STRUCTURED_REASON)) emit(ev);
        }
        return {
          hookSpecificOutput: {
            hookEventName: 'PreToolUse',
            permissionDecision: 'deny',
            permissionDecisionReason: SUBAGENT_STRUCTURED_REASON,
          },
        };
      }
      // A default tool the session excluded is a decided denial. Any other
      // tool goes to canUseTool for a person's decision when the session
      // holds calls (IMM-2063): 'ask' makes the SDK ask even for a tool it
      // would run unasked, such as a read-only one. The hook does not wait,
      // because a hook is bounded by the SDK's hook timeout and a hook
      // failure lets the call go ahead (sdk.d.ts, HookCallbackMatcher).
      const sessionDenied = isToolAllowed(toolName);
      // An mcp__ tool of a server this launch did not configure is denied
      // outright, even where other tools are asked: it is not registered, so
      // there is nothing to run and nothing for a person to decide (IMM-2676).
      // Only where tools are asked does this change anything: otherwise the
      // tool is denied with DENY_REASON, as every non-allowlisted tool is.
      const mcpRefusal = !sessionDenied && this.opts.askPermission === true && !this.opts.unattended ? this.mcpRefusal(toolName) : undefined;
      const mcpUnconfigured = mcpRefusal !== undefined;
      const reason = this.opts.unattended ? UNATTENDED_DENY_REASON : sessionDenied ? SESSION_DENY_REASON : mcpRefusal ?? DENY_REASON;
      if (!sessionDenied && !mcpUnconfigured && this.opts.askPermission && !this.opts.unattended) {
        // A rule a person picked for this session decides the call without
        // asking again (IMM-2011). The hook must answer it itself: its
        // decision overrides the SDK's rule check, so 'ask' here would
        // prompt even when the SDK holds a matching rule.
        const rule = typeof toolName === 'string' ? this.sessionRuleFor(toolName, (input as { tool_input?: unknown }).tool_input) : undefined;
        if (rule === 'allow') {
          return { hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'allow' } };
        }
        if (rule === 'deny') {
          if (toolUseId) {
            for (const ev of mapper.denied(toolUseId, SESSION_RULE_DENY_REASON)) emit(ev);
          }
          return {
            hookSpecificOutput: {
              hookEventName: 'PreToolUse',
              permissionDecision: 'deny',
              permissionDecisionReason: SESSION_RULE_DENY_REASON,
            },
          };
        }
        // A project rule (IMM-2417) allows the call without a prompt, and the
        // stream records it as answered by RULE.
        const toolInput = (input as { tool_input?: unknown }).tool_input;
        const projectRule = typeof toolName === 'string' ? this.projectRuleMatch(toolName, toolInput, typeof (input as { cwd?: unknown }).cwd === 'string' ? (input as { cwd: string }).cwd : undefined) : undefined;
        if (projectRule !== undefined && typeof toolName === 'string') {
          const agentId = (input as { agent_id?: unknown }).agent_id;
          this.recordRuleAllow(
            'hook',
            projectRule,
            toolName,
            toolInput && typeof toolInput === 'object' ? (toolInput as Record<string, unknown>) : {},
            toolUseId,
            typeof agentId === 'string' ? agentId : undefined,
          );
          return { hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'allow' } };
        }
        return { hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'ask' } };
      }
      if (toolUseId) {
        for (const ev of mapper.denied(toolUseId, reason)) emit(ev);
      }
      return {
        hookSpecificOutput: {
          hookEventName: 'PreToolUse',
          permissionDecision: 'deny',
          permissionDecisionReason: reason,
        },
      };
    };
  }

  /**
   * The SDK's permission callback (IMM-2063). It is the SDK's own path for a
   * call that needs a decision: it has no park deadline, carries the call's
   * abort signal, the SDK's suggestions and the tool use id, and takes
   * updatedInput and updatedPermissions back. Several calls can be held at
   * once, each under its own random request id.
   */
  private canUseTool(structured: boolean): CanUseTool {
    return async (toolName, input, options): Promise<PermissionResult> => {
      const mapper = this.mapper;
      const emit = this.emit;
      const toolUseId = options.toolUseID;
      const deny = (message: string): PermissionResult => {
        for (const ev of mapper.denied(toolUseId, message)) emit(ev);
        return { behavior: 'deny', message };
      };
      // The PreToolUse hook has already allowed or denied these; repeat its
      // answer in case the SDK asks anyway.
      if (isToolAllowed(toolName, this.allowed)) return { behavior: 'allow', updatedInput: input };
      if (structured && toolName === STRUCTURED_OUTPUT_TOOL) {
        return options.agentID ? deny(SUBAGENT_STRUCTURED_REASON) : { behavior: 'allow', updatedInput: input };
      }
      if (isToolAllowed(toolName)) return deny(SESSION_DENY_REASON);
      const mcpRefusal = this.mcpRefusal(toolName);
      if (mcpRefusal !== undefined) return deny(mcpRefusal);
      if (toolName === QUESTION_TOOL) return this.askQuestion(input, options, deny);
      if (options.signal.aborted || this.stopped) return deny(CANCEL_REASON);
      // The hook applies the session's picked rules first; repeat them in
      // case the SDK asks anyway.
      const rule = this.sessionRuleFor(toolName, input);
      if (rule === 'deny') return deny(SESSION_RULE_DENY_REASON);
      if (rule === 'allow') return { behavior: 'allow', updatedInput: input };
      const projectRule = this.projectRuleMatch(toolName, input);
      if (projectRule !== undefined) {
        this.recordRuleAllow('canUseTool', projectRule, toolName, input, toolUseId, options.agentID);
        return { behavior: 'allow', updatedInput: input };
      }

      const requestId = randomUUID();
      const { offered, byId } = offerSuggestions(options.suggestions);
      const decision = await new Promise<PermissionResolution | undefined>((resolve) => {
        const onAbort = (): void => {
          this.pendingPermissions.delete(requestId);
          resolve(undefined);
        };
        options.signal.addEventListener('abort', onAbort, { once: true });
        this.pendingPermissions.set(requestId, (d) => {
          options.signal.removeEventListener('abort', onAbort);
          this.pendingPermissions.delete(requestId);
          resolve(d);
        });
        const ask = { requestId, sdkAgentId: options.agentID, toolName, toolInput: input, toolUseId, suggestions: offered };
        for (const ev of mapper.permissionRequested(ask)) emit(ev);
      });

      if (!decision) {
        for (const ev of mapper.permissionResolved(requestId, PermissionOutcome.CANCELLED)) emit(ev);
        return deny(CANCEL_REASON);
      }
      // The resolution echoes the decision applied, so Huddle's audit names
      // it (IMM-2011).
      const audit = { answeredBy: decision.answeredBy ?? PermissionAnswerer.UNSPECIFIED, answerer: decision.answerer ?? '' };
      if (!decision.allow) {
        for (const ev of mapper.permissionResolved(requestId, PermissionOutcome.DENIED, audit)) emit(ev);
        return deny(decision.message || PERSON_DENY_REASON);
      }
      for (const ev of mapper.permissionResolved(requestId, PermissionOutcome.ALLOWED, audit)) emit(ev);
      const rules = (decision.suggestionIds ?? []).flatMap((id) => byId.get(id) ?? []);
      // The harness keeps the picked rules and enforces them itself (see
      // offerSuggestions); updatedPermissions still tells the SDK.
      for (const u of rules) {
        if (u.type !== 'addRules') continue;
        for (const r of u.rules) this.sessionRules.push({ allow: u.behavior === 'allow', rule: r });
      }
      return {
        behavior: 'allow',
        updatedInput: decision.updatedInput ?? input,
        ...(rules.length > 0 ? { updatedPermissions: rules } : {}),
      };
    };
  }

  /**
   * Hold an AskUserQuestion call for a person's answer (IMM-2015): emit
   * QuestionAsked, wait with no deadline of its own for the hub's
   * QuestionAnswer or the call's abort signal, emit QuestionAnswered, and
   * allow the call with the answers in updatedInput, keyed by question text
   * as the SDK expects. A cancel denies it with CANCEL_REASON. The deadline
   * is the server's: an answer by TIMEOUT gives every question
   * TIMEOUT_ANSWER (IMM-2177).
   */
  private async askQuestion(
    input: Record<string, unknown>,
    options: Parameters<CanUseTool>[2],
    deny: (message: string) => PermissionResult,
  ): Promise<PermissionResult> {
    const questions = readQuestions(input);
    if (!questions) return deny(BAD_QUESTION_REASON);
    if (options.signal.aborted || this.stopped) return deny(CANCEL_REASON);
    const mapper = this.mapper;
    const emit = this.emit;
    const requestId = randomUUID();
    const answer = await new Promise<QuestionResolution | undefined>((resolve) => {
      const onAbort = (): void => {
        this.pendingQuestions.delete(requestId);
        resolve(undefined);
      };
      options.signal.addEventListener('abort', onAbort, { once: true });
      this.pendingQuestions.set(requestId, (a) => {
        options.signal.removeEventListener('abort', onAbort);
        this.pendingQuestions.delete(requestId);
        resolve(a);
      });
      const ask = { requestId, sdkAgentId: options.agentID, toolUseId: options.toolUseID, questions };
      for (const ev of mapper.questionAsked(ask)) emit(ev);
    });
    if (!answer) {
      for (const ev of mapper.questionAnswered(requestId, QuestionOutcome.CANCELLED)) emit(ev);
      return deny(CANCEL_REASON);
    }
    const timedOut = answer.answeredBy === PermissionAnswerer.TIMEOUT;
    const answered = questions.map((q, i) => (timedOut ? timedOutAnswer(q) : answerFor(q, answer.replies[i])));
    const audit = { answeredBy: answer.answeredBy ?? PermissionAnswerer.UNSPECIFIED, answerer: answer.answerer ?? '' };
    for (const ev of mapper.questionAnswered(requestId, QuestionOutcome.ANSWERED, answered, audit)) emit(ev);
    const answers: Record<string, string> = {};
    for (const a of answered) answers[a.question] = a.answer;
    return { behavior: 'allow', updatedInput: { ...input, answers } };
  }

  private async drain(seg: Segment): Promise<void> {
    let failure: unknown;
    let failed = false;
    try {
      for await (const m of seg.handle) {
        const rec = m as { type?: unknown; subtype?: unknown; state?: unknown; tasks?: unknown };
        if (rec.type === 'system' && rec.subtype === 'session_state_changed') {
          // Consumed here and not mapped: the mapper's handler for it has
          // been dormant since the SDK began filtering the message, and
          // waking it would change main's reported states.
          // The CLI's own word ends any settling; the settle timer checks.
          if (typeof rec.state === 'string') seg.state = rec.state;
          // IMM-2455: a /compact is closed by its result; the CLI going idle
          // again after it ran closes one that sent none.
          const c = this.compacting;
          if (c && c.seg === seg) {
            // Not once the compaction has STARTED: then its PostCompact (or
            // the result, the query's end or the bound) closes it, so an
            // idle that comes first cannot fail a compaction that is working.
            if (rec.state === 'idle' && c.sawRunning && !this.mapper.compactStarted()) this.settleCompaction(seg);
            else if (rec.state !== 'idle') c.sawRunning = true;
          }
          this.pump();
          continue;
        }
        if (rec.type === 'system' && rec.subtype === 'background_tasks_changed' && Array.isArray(rec.tasks)) {
          const next = liveTasks(rec.tasks);
          // A task left while the CLI reads idle: its notification turn may
          // be about to start, and the CLI says running only once it does.
          if (next.length < seg.tasks.length && seg.state === 'idle') {
            this.startSettling(seg, 'a background task just finished, and the agent may still take up its result');
          }
          seg.tasks = next;
        }
        if (rec.type === 'system' && rec.subtype === 'background_tasks_changed') {
          // IMM-2926: swap() awaits the old query's drain before launch() makes
          // the next one live, so two queries never report at once and this
          // seg is the only reporter: no guard on this.live is needed.
          this.bgSeg = seg;
        }
        const compactingHere = this.compacting?.seg === seg;
        this.emitFor(seg, this.mapper.message(m));
        // A result ends a turn; session_state_changed (above) is the other
        // message that can make the query quiet.
        if (rec.type === 'result') {
          // IMM-2455: the mapper settled a compaction on this result; the
          // runner lifts its hold and reads the context. Else a turn of the
          // conversation closed, and its fill is read.
          if (compactingHere && !this.mapper.compactPending()) this.settleCompaction(seg, undefined, []);
          else if (!this.mapper.turnOpen()) this.readContext(seg);
          this.pump();
        }
      }
    } catch (err) {
      failure = err;
      failed = true;
    }
    // IMM-2926: its background tasks die with it, so the list clears.
    if (this.bgSeg === seg) {
      this.bgSeg = undefined;
      this.emitFor(seg, this.mapper.backgroundTasksEnded());
    }
    // Whatever ended it, this query's pending notice ends with it (IMM-2205).
    // swap() awaits this before it launches the next query.
    this.mapper.queryEnded();
    // A compaction running in it ends with it (IMM-2455), as stopped when
    // stop() ended the query.
    // It is closed here without reading the context or moving the queue on:
    // what follows decides what becomes of the session.
    const c = this.compacting;
    if (c?.seg === seg) {
      this.compacting = undefined;
      if (c.timer) clearTimeout(c.timer);
      for (const ev of this.mapper.compactSettled(this.stopped ? COMPACT_STOPPED_MID_REASON : COMPACT_QUERY_ENDED_REASON)) this.emit(ev);
    }
    if (seg.closing || seg !== this.live) {
      // The runner ended this query itself (a swap, or stop()). The SDK may
      // throw on the way out, for example after an error result; that is not
      // a failure of the session, but it is reported rather than dropped.
      if (failed) this.opts.onError?.(new Error(`the SDK query failed while closing: ${errorText(failure)}`));
      return;
    }
    if (seg.key === '' && !seg.fresh) {
      // The session's unstructured query ended on its own: nothing can answer
      // prompts now. Close out every agent the mapper still holds; a second
      // finishAll (main.ts does one too) is a no-op.
      if (failed) {
        if (this.opts.onError) this.opts.onError(failure);
        else process.stderr.write('harness: SDK session failed\n');
      }
      // A prompt it was running fails with the reason rather than staying
      // open: the result that would have closed it may never name it
      // (a crash's zeroed result carries no user_message_uuid, IMM-2196).
      this.emitFor(seg, this.mapper.failOpenTurn(QUERY_ENDED_REASON));
      // So does one still waiting to be sent (one that needs another reply
      // format waits with no bound, IMM-2201): nothing is left to send it.
      for (const q of this.queue.splice(0)) this.failUnsent(q, QUERY_ENDED_REASON);
      for (const ev of this.mapper.failSubagents(SUBAGENT_QUERY_ENDED_REASON)) this.emit(ev);
      this.cancelHeld();
      this.endSessionNow();
      return;
    }
    // A structured query ended on its own (IMM-2192), for example on a schema
    // the SDK could not compile, or a fresh one did (IMM-2221): fail the turn
    // it was running and the sub-agents it ran with the reason, cancel its
    // held calls, and let pump go on in a new query so the session lives.
    if (failed) this.opts.onError?.(failure);
    const detail = failed ? errorText(failure) : 'the SDK query ended before the turn did';
    const reason = `${seg.fresh ? FRESH_QUERY_FAILED_REASON : STRUCTURED_QUERY_FAILED_REASON}: ${detail}`;
    seg.closing = true;
    seg.ended = reason;
    seg.inFlight = 0;
    for (const ev of this.mapper.failOpenTurn(reason)) this.emit(ev);
    for (const ev of this.mapper.failSubagents(SUBAGENT_QUERY_ENDED_REASON)) this.emit(ev);
    this.cancelHeld(true);
    this.pump();
  }
}

/** The non-ambient tasks of a background_tasks_changed payload. */
function liveTasks(tasks: unknown[]): Array<{ type: string }> {
  const out: Array<{ type: string }> = [];
  for (const t of tasks) {
    if (t === null || typeof t !== 'object') continue;
    const r = t as { task_type?: unknown; ambient?: unknown };
    if (r.ambient === true) continue;
    out.push({ type: typeof r.task_type === 'string' ? r.task_type : '' });
  }
  return out;
}

/** "2 sub-agents and 1 shell task are still running", from the task types. */
export function describeTasks(tasks: ReadonlyArray<{ type: string }>): string {
  const names: Record<string, [string, string]> = {
    local_agent: ['sub-agent', 'sub-agents'],
    local_bash: ['shell task', 'shell tasks'],
    monitor: ['monitor task', 'monitor tasks'],
  };
  const counts = new Map<string, number>();
  for (const t of tasks) {
    const label = t.type in names ? t.type : '';
    counts.set(label, (counts.get(label) ?? 0) + 1);
  }
  const parts = [...counts].map(([type, n]) => {
    const [one, many] = names[type] ?? ['background task', 'background tasks'];
    return `${n} ${n === 1 ? one : many}`;
  });
  const list = parts.length > 1 ? `${parts.slice(0, -1).join(', ')} and ${parts.at(-1)}` : parts[0]!;
  return `${list} ${tasks.length === 1 ? 'is' : 'are'} still running`;
}

/** An error's message, or its text. */
function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

/** A QueryHandle for a query() that threw: its stream fails with that error. */
function failedQuery(err: unknown): QueryHandle {
  return {
    [Symbol.asyncIterator]: () => ({ next: () => Promise.reject(err) }),
    interrupt: async () => undefined,
    close: () => undefined,
  };
}

// A push-based AsyncIterable: the SDK pulls prompts as they arrive, so
// prompt() never waits for a turn to end. When closed, pending pulls resolve
// as done and further pushes are rejected.
class Stream<T> implements AsyncIterable<T> {
  private pending: T[] = [];
  private waiters: Array<(r: IteratorResult<T>) => void> = [];
  private closed = false;

  push(value: T): void {
    if (this.closed) throw new Error('stream: push() after close()');
    const waiter = this.waiters.shift();
    if (waiter) {
      waiter({ value, done: false });
      return;
    }
    this.pending.push(value);
  }

  close(): void {
    if (this.closed) return;
    this.closed = true;
    for (const w of this.waiters.splice(0)) w({ value: undefined, done: true });
  }

  [Symbol.asyncIterator](): AsyncIterator<T> {
    const self = this;
    return {
      next(): Promise<IteratorResult<T>> {
        const value = self.pending.shift();
        if (value !== undefined) return Promise.resolve({ value, done: false });
        if (self.closed) return Promise.resolve({ value: undefined, done: true });
        return new Promise((resolve) => self.waiters.push(resolve));
      },
    };
  }
}
