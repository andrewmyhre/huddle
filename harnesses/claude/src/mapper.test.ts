import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { afterEach, describe, it, expect, vi } from 'vitest';
import { FINISHED_AGENT_TTL_MS, Mapper, type MapperOptions } from './mapper.js';
import { redactionValues } from './redact-values.js';
import { countedTurnIds, FakeCli, stamped } from './cliStamp.js';
import {
  Activity,
  AgentState,
  BackgroundTaskKind,
  CompactionPhase,
  CompactionTrigger,
  HookCategory,
  HookSource,
  ToolStatus,
  type AgentEvent,
  type AgentFinished,
  type AgentStarted,
  type BackgroundTasksChanged,
  type Compaction,
  type Hook,
  type Progress,
  type ProviderError,
  type Snapshot,
  type StateChanged,
  TaskStatus,
  type TaskUpdated,
  type ToolFinished,
  type ToolStarted,
  type TurnCompleted,
  type TurnStarted,
  type Usage,
  type WorkspaceChanged,
} from './gen/huddle/harness/v1/harness_pb.js';

const MODEL = 'test-model';
const PROVIDER = 'test-provider';
const MAX_PAYLOAD_BYTES = 64 * 1024;

// Agent ids as recorded in the captures (stable while the captures are frozen).
const SINGLE_SUB = 'a8e25ad422f728821';
const STATE_SUB = 'a3901a8126e5a6850';
const PAR_SUB_MAIN = 'a8c81db990c7a18a1';
const PAR_SUB_SUB = 'a1d306f69f10ee55d';
const MAIN = 'main';

function makeMapper(opts: Partial<MapperOptions> = {}): Mapper {
  return new Mapper({ model: MODEL, provider: PROVIDER, now: () => new Date(1_700_000_000_000), newTurnId: countedTurnIds(), ...opts });
}

/** A mapper that has already announced main, so the next call's first event is its own. */
function primed(mapper: Mapper): Mapper {
  mapper.message({ type: 'system', subtype: 'init', session_id: 'primed-session' });
  return mapper;
}

function kind<T>(event: AgentEvent, name: string): T {
  if (event.kind.case !== name) throw new Error(`expected kind ${name}, got ${event.kind.case}`);
  return event.kind.value as unknown as T;
}

// SDK-message fixtures matching the shapes in the capture files.
const init = (session_id = 'test-session') => ({ type: 'system', subtype: 'init', session_id });
const assistantText = (text: string, parentToolUseId: string | null = null) => ({
  type: 'assistant',
  parent_tool_use_id: parentToolUseId,
  message: { content: [{ type: 'text', text }] },
});
const assistantToolUse = (id: string, name: string, input: unknown = {}) => ({
  type: 'assistant',
  parent_tool_use_id: null,
  message: { content: [{ type: 'tool_use', id, name, input }] },
});
const toolResult = (id: string, is_error = false) => ({
  type: 'user',
  message: { content: [{ type: 'tool_result', tool_use_id: id, is_error }] },
});
const taskStarted = (task_id: string, tool_use_id: string, subagent_type = 'worker') => ({
  type: 'system',
  subtype: 'task_started',
  task_id,
  tool_use_id,
  subagent_type,
});

// ---- replay helpers --------------------------------------------------------

const CAPTURE_DIR = fileURLToPath(new URL('../../../docs/harness-sdks/', import.meta.url));

type CaptureRow = { kind?: string; data?: Record<string, unknown> };

// The prototype that produced the parallel capture ran a policy that denied
// Write under `sub/`; replay that decision through the mapper's denied() path.
function prototypeDeny(row: CaptureRow): string | null {
  if (row.data?.toolName !== 'Write') return null;
  const input = row.data?.input as { file_path?: string } | undefined;
  return input?.file_path?.includes('/sub/')
    ? 'Denied by prototype policy: writes under sub/ are not allowed.'
    : null;
}

const PROMPT_ID = 'prompt-1';

/**
 * The events with every AgentModelChanged (IMM-2624) taken out and the later
 * seqs of its lane closed up, so the event-for-event tables below keep the
 * numbering they were written with; the model events have their own test.
 * The removed events are returned separately, and `shift` is how many each
 * agent had, for the snapshot's lastSeq.
 */
function withoutModelEvents(all: AgentEvent[]): { events: AgentEvent[]; modelEvents: AgentEvent[]; shift: Map<string, bigint> } {
  const shift = new Map<string, bigint>();
  const events: AgentEvent[] = [];
  const modelEvents: AgentEvent[] = [];
  for (const e of all) {
    if (e.kind.case === 'agentModelChanged') {
      modelEvents.push(e);
      shift.set(e.agentId, (shift.get(e.agentId) ?? 0n) + 1n);
      continue;
    }
    e.seq -= shift.get(e.agentId) ?? 0n;
    events.push(e);
  }
  return { events, modelEvents, shift };
}

function replay(file: string): { mapper: Mapper; events: AgentEvent[]; modelEvents: AgentEvent[]; shift: Map<string, bigint> } {
  const mapper = makeMapper();
  const raw: AgentEvent[] = [];
  const events = raw;
  // Each capture starts with the harness sending one prompt; any later turn
  // is SDK-driven (a background sub-agent finishing) and must stay unnamed.
  // The captures predate prompt uuids (IMM-2196), so their frames are
  // stamped here the way the CLI stamps the prompt's turn (cliStamp.ts).
  const cli = new FakeCli();
  cli.send(mapper.promptSent(PROMPT_ID));
  for (const line of readFileSync(CAPTURE_DIR + file, 'utf8').split('\n')) {
    if (!line.trim()) continue;
    const row = JSON.parse(line) as CaptureRow;
    if (row.kind === 'message') {
      for (const f of row.data ? cli.frames(row.data) : [row.data]) events.push(...mapper.message(f));
    } else if (row.kind === 'hook') {
      const input = (row.data?.input ?? {}) as Record<string, unknown>;
      events.push(...mapper.hook(input, typeof row.data?.toolUseId === 'string' ? row.data.toolUseId : undefined));
    } else if (row.kind === 'canUseTool') {
      const reason = prototypeDeny(row);
      const toolId = (row.data?.opts as { toolUseID?: string } | undefined)?.toolUseID;
      if (reason && toolId) events.push(...mapper.denied(toolId, reason));
    }
    // meta and stderr rows have no mapper surface.
  }
  return { mapper, ...withoutModelEvents(raw) };
}

type ExpectRow = {
  agent: string;
  seq: number;
  case: string;
  payloadIncludes?: string;
  [key: string]: unknown;
};

function expectSequence(actual: AgentEvent[], rows: ExpectRow[]): void {
  expect(actual).toHaveLength(rows.length);
  actual.forEach((event, i) => {
    const row = rows[i];
    const flat: Record<string, unknown> = { agent: event.agentId, seq: Number(event.seq), case: event.kind.case, ...event.kind.value };
    for (const [key, want] of Object.entries(row)) {
      const label = `row ${i + 1} [${row.case}] ${key}`;
      if (key === 'payloadIncludes' && typeof want === 'string') {
        expect(String(flat.payloadJson), label).toContain(want);
      } else if (want instanceof RegExp) {
        expect(String(flat[key]), label).toMatch(want);
      } else {
        expect(flat[key], label).toBe(want);
      }
    }
  });
}

function assertSeqLanes(events: AgentEvent[]): void {
  const seqsByAgent = new Map<string, number[]>();
  for (const event of events) {
    const seqs = seqsByAgent.get(event.agentId) ?? [];
    seqs.push(Number(event.seq));
    seqsByAgent.set(event.agentId, seqs);
  }
  for (const [agent, seqs] of seqsByAgent) {
    seqs.forEach((seq, i) => expect(seq, `seq lane of ${agent} at ${i}`).toBe(i + 1));
  }
}

/** Every ToolStarted has exactly one ToolFinished, on the same agent, after it. */
function assertToolPairs(events: AgentEvent[]): void {
  const started = new Map<string, string>();
  const finished = new Map<string, number>();
  for (const e of events) {
    if (e.kind.case === 'toolStarted') {
      expect(started.has(e.kind.value.toolCallId), `repeated ToolStarted ${e.kind.value.toolCallId}`).toBe(false);
      started.set(e.kind.value.toolCallId, e.agentId);
    } else if (e.kind.case === 'toolFinished') {
      const id = e.kind.value.toolCallId;
      expect(started.get(id), `ToolFinished ${id} before or without ToolStarted, or on another agent`).toBe(e.agentId);
      finished.set(id, (finished.get(id) ?? 0) + 1);
    }
  }
  expect(started.size).toBeGreaterThan(0);
  for (const id of started.keys()) expect(finished.get(id), `ToolFinished count for ${id}`).toBe(1);
}

/** Each sub-agent's parent tool call is an Agent tool call its parent issued. */
function assertParents(events: AgentEvent[]): void {
  const agentCalls = new Map<string, string>();
  for (const e of events) {
    if (e.kind.case === 'toolStarted' && e.kind.value.name === 'Agent') agentCalls.set(e.kind.value.toolCallId, e.agentId);
  }
  const subs = events.filter((e) => e.kind.case === 'agentStarted' && e.agentId !== MAIN);
  expect(subs.length).toBeGreaterThan(0);
  for (const e of subs) {
    const v = kind<AgentStarted>(e, 'agentStarted');
    expect(agentCalls.get(v.parentToolCallId), `parent of ${e.agentId}`).toBe(v.parentAgentId);
  }
  expect(subs.length).toBe(agentCalls.size);
}

function projectSnapshot(snapshot: Snapshot, shift = new Map<string, bigint>()): unknown[] {
  return snapshot.agents.map((a) => ({
    agentId: a.agentId,
    parentAgentId: a.parentAgentId,
    name: a.name,
    background: a.background,
    state: a.state,
    lastSeq: a.lastSeq - (shift.get(a.agentId) ?? 0n),
    sessionId: a.sessionId,
    toolsInFlight: a.toolsInFlight.length,
    cwd: a.cwd,
  }));
}

describe('Mapper replay of captured sessions', () => {
  it('maps the single-sub-agent capture, event for event', () => {
    const { mapper, events, shift } = replay('claude-stream-single.jsonl');
    const S = { name: 'counter', parentAgentId: MAIN, parentToolCallId: 'call_e6idsxnu', background: true };
    expectSequence(events, [
      { agent: MAIN, seq: 1, case: 'agentStarted', name: 'main', parentAgentId: '', parentToolCallId: '', background: false, model: MODEL, provider: PROVIDER, sessionId: '4bcc2bca-01a4-4209-9b4b-2798d71dfcc4' },
      { agent: MAIN, seq: 2, case: 'hook', name: 'UserPromptSubmit', category: HookCategory.TURN, source: HookSource.HOOK, toolCallId: '', toolName: '', sdkAgentId: '', turnId: '', truncated: false, error: '', payloadIncludes: 'count the files' },
      // system/init carries the session's cwd: main's first WorkspaceChanged.
      { agent: MAIN, seq: 3, case: 'workspaceChanged', cwd: '$PROTO/claude/work-ggot5r', worktreePath: '', worktreeRemoved: false },
      // The CLI's replay echo of the prompt (IMM-2209): it takes the prompt in.
      { agent: MAIN, seq: 4, case: 'promptConsumed', promptId: PROMPT_ID },
      { agent: MAIN, seq: 5, case: 'turnStarted', turnId: 'turn-1', promptId: PROMPT_ID },
      { agent: MAIN, seq: 6, case: 'stateChanged', state: AgentState.WORKING, activity: Activity.UNSPECIFIED, reason: '' },
      { agent: MAIN, seq: 7, case: 'thought', text: /^The user is asking to use the / },
      { agent: MAIN, seq: 8, case: 'toolStarted', toolCallId: 'call_e6idsxnu', name: 'Agent' },
      { agent: MAIN, seq: 9, case: 'hook', name: 'PreToolUse', category: HookCategory.TOOL, toolCallId: 'call_e6idsxnu', toolName: 'Agent', sdkAgentId: '' },
      // IMM-2926: the capture's own background_tasks_changed frames, a local_agent task live and then none.
      { agent: MAIN, seq: 10, case: 'backgroundTasksChanged' },
      { agent: SINGLE_SUB, seq: 1, case: 'agentStarted', ...S },
      { agent: SINGLE_SUB, seq: 2, case: 'stateChanged', state: AgentState.WORKING, activity: Activity.UNSPECIFIED, reason: '' },
      { agent: SINGLE_SUB, seq: 3, case: 'hook', name: 'SubagentStart', category: HookCategory.SUBAGENT, toolCallId: '', toolName: '', sdkAgentId: SINGLE_SUB },
      { agent: MAIN, seq: 11, case: 'hook', name: 'PostToolUse', category: HookCategory.TOOL, toolCallId: 'call_e6idsxnu', toolName: 'Agent', sdkAgentId: '' },
      { agent: MAIN, seq: 12, case: 'toolFinished', toolCallId: 'call_e6idsxnu', status: ToolStatus.SUCCEEDED, error: '' },
      { agent: MAIN, seq: 13, case: 'hook', name: 'PostToolBatch', category: HookCategory.TOOL, toolCallId: '', toolName: '', sdkAgentId: '' },
      { agent: SINGLE_SUB, seq: 4, case: 'thought', text: /^The user is asking me to count/ },
      { agent: SINGLE_SUB, seq: 5, case: 'toolStarted', toolCallId: 'call_ruemv2w8', name: 'Bash' },
      { agent: SINGLE_SUB, seq: 6, case: 'progress', summary: '', lastTool: 'Bash' },
      { agent: SINGLE_SUB, seq: 7, case: 'hook', name: 'PreToolUse', category: HookCategory.TOOL, toolCallId: 'call_ruemv2w8', toolName: 'Bash', sdkAgentId: SINGLE_SUB },
      { agent: SINGLE_SUB, seq: 8, case: 'hook', name: 'PostToolUse', category: HookCategory.TOOL, toolCallId: 'call_ruemv2w8', toolName: 'Bash', sdkAgentId: SINGLE_SUB },
      { agent: SINGLE_SUB, seq: 9, case: 'toolFinished', toolCallId: 'call_ruemv2w8', status: ToolStatus.SUCCEEDED, error: '' },
      { agent: SINGLE_SUB, seq: 10, case: 'hook', name: 'PostToolBatch', category: HookCategory.TOOL, toolCallId: '', toolName: '', sdkAgentId: SINGLE_SUB },
      { agent: MAIN, seq: 14, case: 'thought', text: /^The agent is running in the ba/ },
      { agent: MAIN, seq: 15, case: 'message', text: /^I've launched the counter sub-agent/ },
      { agent: MAIN, seq: 16, case: 'hook', name: 'Stop', category: HookCategory.TURN, toolCallId: '', toolName: '', sdkAgentId: '' },
      { agent: MAIN, seq: 17, case: 'turnCompleted', turnId: 'turn-1', promptId: PROMPT_ID, success: true, error: '' },
      { agent: MAIN, seq: 18, case: 'usage', inputTokens: 12926n, outputTokens: 330n, cacheReadTokens: 10835n, cacheWriteTokens: 0n, costUsd: 0.0782975, model: 'qwen3.8:27b', turnId: 'turn-1' },
      { agent: MAIN, seq: 19, case: 'stateChanged', state: AgentState.IDLE, activity: Activity.UNSPECIFIED, reason: '' },
      { agent: SINGLE_SUB, seq: 11, case: 'thought', text: /^There are 4 files in the direc/ },
      { agent: SINGLE_SUB, seq: 12, case: 'message', text: '4' },
      { agent: SINGLE_SUB, seq: 13, case: 'hook', name: 'SubagentStop', category: HookCategory.SUBAGENT, toolCallId: '', toolName: '', sdkAgentId: SINGLE_SUB },
      { agent: SINGLE_SUB, seq: 14, case: 'agentFinished', state: AgentState.STOPPED, error: '' },
      { agent: MAIN, seq: 20, case: 'backgroundTasksChanged' },
      { agent: MAIN, seq: 21, case: 'hook', name: 'UserPromptSubmit', category: HookCategory.TURN, toolCallId: '', toolName: '', sdkAgentId: '' },
      { agent: MAIN, seq: 22, case: 'turnStarted', turnId: 'turn-2', promptId: '' },
      { agent: MAIN, seq: 23, case: 'stateChanged', state: AgentState.WORKING, activity: Activity.UNSPECIFIED, reason: '' },
      { agent: MAIN, seq: 24, case: 'thought', text: /^The counter agent has complete/ },
      { agent: MAIN, seq: 25, case: 'message', text: /^The counter sub-agent reports \*\*4 files\*\*/ },
      { agent: MAIN, seq: 26, case: 'hook', name: 'Stop', category: HookCategory.TURN, toolCallId: '', toolName: '', sdkAgentId: '' },
      { agent: MAIN, seq: 27, case: 'turnCompleted', turnId: 'turn-2', promptId: '', success: true, error: '' },
      { agent: MAIN, seq: 28, case: 'usage', inputTokens: 422n, outputTokens: 75n, cacheReadTokens: 13253n, cacheWriteTokens: 0n, costUsd: 0.088909 - 0.0782975, model: 'qwen3.8:27b', turnId: 'turn-2' },
      { agent: MAIN, seq: 29, case: 'stateChanged', state: AgentState.IDLE, activity: Activity.UNSPECIFIED, reason: '' },
    ]);
    // The capture's two payloads, as recorded: the sub-agent as a live AGENT task (its description is the Agent call's), then none.
    const bg = events.filter((e) => e.kind.case === 'backgroundTasksChanged').map((e) => kind<BackgroundTasksChanged>(e, 'backgroundTasksChanged').tasks);
    expect(bg.map((t) => t.map((x) => [x.taskId, x.kind, x.description]))).toEqual([[[SINGLE_SUB, BackgroundTaskKind.AGENT, 'Count files in directory']], []]);
    assertSeqLanes(events);
    assertToolPairs(events);
    assertParents(events);
    expect(projectSnapshot(mapper.snapshot('single'), shift)).toEqual([
      { agentId: MAIN, parentAgentId: '', name: 'main', background: false, state: AgentState.IDLE, lastSeq: 29n, sessionId: '4bcc2bca-01a4-4209-9b4b-2798d71dfcc4', toolsInFlight: 0, cwd: '$PROTO/claude/work-ggot5r' },
      { agentId: SINGLE_SUB, parentAgentId: MAIN, name: 'counter', background: true, state: AgentState.STOPPED, lastSeq: 14n, sessionId: '', toolsInFlight: 0, cwd: '' },
    ]);
  });

  it('maps the state-machine capture, event for event', () => {
    const { mapper, events, shift } = replay('claude-stream-single-state.jsonl');
    const S = { name: 'counter', parentAgentId: MAIN, parentToolCallId: 'call_yk83swrh', background: false };
    expectSequence(events, [
      { agent: MAIN, seq: 1, case: 'agentStarted', name: 'main', parentAgentId: '', parentToolCallId: '', background: false, model: MODEL, provider: PROVIDER, sessionId: '922cb054-c427-4c81-88af-49702959f0b0' },
      { agent: MAIN, seq: 2, case: 'hook', name: 'UserPromptSubmit', category: HookCategory.TURN, toolCallId: '', toolName: '', sdkAgentId: '' },
      // system/init carries the session's cwd: main's first WorkspaceChanged.
      { agent: MAIN, seq: 3, case: 'workspaceChanged', cwd: '$PROTO/claude/work-Jqvuya', worktreePath: '', worktreeRemoved: false },
      // The CLI's replay echo of the prompt (IMM-2209): it takes the prompt in.
      { agent: MAIN, seq: 4, case: 'promptConsumed', promptId: PROMPT_ID },
      { agent: MAIN, seq: 5, case: 'turnStarted', turnId: 'turn-1', promptId: PROMPT_ID },
      { agent: MAIN, seq: 6, case: 'stateChanged', state: AgentState.WORKING, activity: Activity.UNSPECIFIED, reason: '' },
      { agent: MAIN, seq: 7, case: 'thought', text: /^The user is explicitly asking / },
      { agent: MAIN, seq: 8, case: 'toolStarted', toolCallId: 'call_yk83swrh', name: 'Agent' },
      { agent: MAIN, seq: 9, case: 'hook', name: 'PreToolUse', category: HookCategory.TOOL, toolCallId: 'call_yk83swrh', toolName: 'Agent', sdkAgentId: '' },
      { agent: STATE_SUB, seq: 1, case: 'agentStarted', ...S },
      { agent: STATE_SUB, seq: 2, case: 'stateChanged', state: AgentState.WORKING, activity: Activity.UNSPECIFIED, reason: '' },
      { agent: STATE_SUB, seq: 3, case: 'hook', name: 'SubagentStart', category: HookCategory.SUBAGENT, toolCallId: '', toolName: '', sdkAgentId: STATE_SUB },
      // PreToolUse fired before the harness saw the tool_use; the hook still names the call.
      { agent: STATE_SUB, seq: 4, case: 'thought', text: /^The user is asking to count th/ },
      { agent: STATE_SUB, seq: 5, case: 'progress', summary: '', lastTool: 'Bash' },
      { agent: STATE_SUB, seq: 6, case: 'hook', name: 'PreToolUse', category: HookCategory.TOOL, toolCallId: 'call_fydvmhoo', toolName: 'Bash', sdkAgentId: STATE_SUB },
      { agent: STATE_SUB, seq: 7, case: 'toolStarted', toolCallId: 'call_fydvmhoo', name: 'Bash' },
      { agent: STATE_SUB, seq: 8, case: 'hook', name: 'PostToolUse', category: HookCategory.TOOL, toolCallId: 'call_fydvmhoo', toolName: 'Bash', sdkAgentId: STATE_SUB },
      { agent: STATE_SUB, seq: 9, case: 'toolFinished', toolCallId: 'call_fydvmhoo', status: ToolStatus.SUCCEEDED, error: '' },
      { agent: STATE_SUB, seq: 10, case: 'hook', name: 'PostToolBatch', category: HookCategory.TOOL, toolCallId: '', toolName: '', sdkAgentId: STATE_SUB },
      { agent: STATE_SUB, seq: 11, case: 'thought', text: /^4 entries: a\.txt, b\.txt, c\.txt/ },
      { agent: STATE_SUB, seq: 12, case: 'progress', summary: '', lastTool: 'Bash' },
      { agent: STATE_SUB, seq: 13, case: 'hook', name: 'PreToolUse', category: HookCategory.TOOL, toolCallId: 'call_cf4paiq5', toolName: 'Bash', sdkAgentId: STATE_SUB },
      { agent: STATE_SUB, seq: 14, case: 'toolStarted', toolCallId: 'call_cf4paiq5', name: 'Bash' },
      { agent: STATE_SUB, seq: 15, case: 'hook', name: 'PostToolUse', category: HookCategory.TOOL, toolCallId: 'call_cf4paiq5', toolName: 'Bash', sdkAgentId: STATE_SUB },
      { agent: STATE_SUB, seq: 16, case: 'toolFinished', toolCallId: 'call_cf4paiq5', status: ToolStatus.SUCCEEDED, error: '' },
      { agent: STATE_SUB, seq: 17, case: 'hook', name: 'PostToolBatch', category: HookCategory.TOOL, toolCallId: '', toolName: '', sdkAgentId: STATE_SUB },
      { agent: STATE_SUB, seq: 18, case: 'thought', text: /^Top level: 3 files \(a\.txt, b\.t/ },
      { agent: STATE_SUB, seq: 19, case: 'message', text: /^\*\*3\*\* \(top-level only/ },
      { agent: STATE_SUB, seq: 20, case: 'hook', name: 'SubagentStop', category: HookCategory.SUBAGENT, toolCallId: '', toolName: '', sdkAgentId: STATE_SUB },
      { agent: STATE_SUB, seq: 21, case: 'agentFinished', state: AgentState.STOPPED, error: '' },
      { agent: MAIN, seq: 10, case: 'hook', name: 'PostToolUse', category: HookCategory.TOOL, toolCallId: 'call_yk83swrh', toolName: 'Agent', sdkAgentId: '' },
      { agent: MAIN, seq: 11, case: 'toolFinished', toolCallId: 'call_yk83swrh', status: ToolStatus.SUCCEEDED, error: '' },
      { agent: MAIN, seq: 12, case: 'hook', name: 'PostToolBatch', category: HookCategory.TOOL, toolCallId: '', toolName: '', sdkAgentId: '' },
      { agent: MAIN, seq: 13, case: 'thought', text: /^The sub\-agent counted 3 files\./ },
      { agent: MAIN, seq: 14, case: 'message', text: /^The sub-agent reports \*\*3 files\*\*/ },
      { agent: MAIN, seq: 15, case: 'hook', name: 'Stop', category: HookCategory.TURN, toolCallId: '', toolName: '', sdkAgentId: '' },
      { agent: MAIN, seq: 16, case: 'turnCompleted', turnId: 'turn-1', promptId: PROMPT_ID, success: true, error: '' },
      { agent: MAIN, seq: 17, case: 'usage', inputTokens: 13324n, outputTokens: 738n, cacheReadTokens: 15470n, cacheWriteTokens: 0n, costUsd: 0.092805, model: 'qwen3.8:27b', turnId: 'turn-1' },
      { agent: MAIN, seq: 18, case: 'stateChanged', state: AgentState.IDLE, activity: Activity.UNSPECIFIED, reason: '' },
    ]);
    assertSeqLanes(events);
    assertToolPairs(events);
    assertParents(events);
    expect(projectSnapshot(mapper.snapshot('state'), shift)).toEqual([
      { agentId: MAIN, parentAgentId: '', name: 'main', background: false, state: AgentState.IDLE, lastSeq: 18n, sessionId: '922cb054-c427-4c81-88af-49702959f0b0', toolsInFlight: 0, cwd: '$PROTO/claude/work-Jqvuya' },
      { agentId: STATE_SUB, parentAgentId: MAIN, name: 'counter', background: false, state: AgentState.STOPPED, lastSeq: 21n, sessionId: '', toolsInFlight: 0, cwd: '' },
    ]);
  });

  it('names each agent its own model from the capture (IMM-2624)', () => {
    // The capture's messages carry message.model and parent_tool_use_id: both agents ran
    // on the provider's model, which AgentStarted could not know (main was
    // started as MODEL, the sub-agent as unknown).
    const { mapper, modelEvents } = replay('claude-stream-single-state.jsonl');
    const want = [
      [STATE_SUB, 'qwen3.8:27b'],
      [MAIN, 'qwen3.8:27b'],
    ].sort();
    expect(modelEvents.map((e) => [e.agentId, (e.kind.value as { model: string }).model]).sort()).toEqual(want);
    expect(mapper.snapshot('m').agents.map((a) => [a.agentId, a.model]).sort()).toEqual(want);
  });

  it('maps the parallel-write capture, event for event (incl. denied writes)', () => {
    const { mapper, events, shift } = replay('claude-stream-parallel-write.jsonl');
    const DENIED = { status: ToolStatus.DENIED, error: 'Denied by prototype policy: writes under sub/ are not allowed.' };
    const SA = { name: 'counter', parentAgentId: MAIN, parentToolCallId: 'call_69tszsx4', background: false };
    const SB = { name: 'counter', parentAgentId: MAIN, parentToolCallId: 'call_vdi15our', background: false };
    const a: ExpectRow[] = [
      { agent: MAIN, seq: 1, case: 'agentStarted', name: 'main', parentAgentId: '', parentToolCallId: '', background: false, model: MODEL, provider: PROVIDER, sessionId: '511664b0-71c0-466c-b616-70110363a469' },
      { agent: MAIN, seq: 2, case: 'hook', name: 'UserPromptSubmit', category: HookCategory.TURN, toolCallId: '', toolName: '', sdkAgentId: '' },
      // system/init carries the session's cwd: main's first WorkspaceChanged.
      { agent: MAIN, seq: 3, case: 'workspaceChanged', cwd: '$PROTO/claude/work-eY5BSe', worktreePath: '', worktreeRemoved: false },
      // The CLI's replay echo of the prompt (IMM-2209): it takes the prompt in.
      { agent: MAIN, seq: 4, case: 'promptConsumed', promptId: PROMPT_ID },
      { agent: MAIN, seq: 5, case: 'turnStarted', turnId: 'turn-1', promptId: PROMPT_ID },
      { agent: MAIN, seq: 6, case: 'stateChanged', state: AgentState.WORKING, activity: Activity.UNSPECIFIED, reason: '' },
      { agent: MAIN, seq: 7, case: 'thought', text: /^I'll use the counter subagent / },
      { agent: MAIN, seq: 8, case: 'toolStarted', toolCallId: 'call_69tszsx4', name: 'Agent' },
      { agent: MAIN, seq: 9, case: 'hook', name: 'PreToolUse', category: HookCategory.TOOL, toolCallId: 'call_69tszsx4', toolName: 'Agent', sdkAgentId: '' },
      { agent: PAR_SUB_MAIN, seq: 1, case: 'agentStarted', ...SA },
      { agent: PAR_SUB_MAIN, seq: 2, case: 'stateChanged', state: AgentState.WORKING, activity: Activity.UNSPECIFIED, reason: '' },
      { agent: PAR_SUB_MAIN, seq: 3, case: 'hook', name: 'SubagentStart', category: HookCategory.SUBAGENT, toolCallId: '', toolName: '', sdkAgentId: PAR_SUB_MAIN },
      { agent: MAIN, seq: 10, case: 'toolStarted', toolCallId: 'call_vdi15our', name: 'Agent' },
      { agent: MAIN, seq: 11, case: 'hook', name: 'PreToolUse', category: HookCategory.TOOL, toolCallId: 'call_vdi15our', toolName: 'Agent', sdkAgentId: '' },
      { agent: PAR_SUB_SUB, seq: 1, case: 'agentStarted', ...SB },
      { agent: PAR_SUB_SUB, seq: 2, case: 'stateChanged', state: AgentState.WORKING, activity: Activity.UNSPECIFIED, reason: '' },
      { agent: PAR_SUB_SUB, seq: 3, case: 'hook', name: 'SubagentStart', category: HookCategory.SUBAGENT, toolCallId: '', toolName: '', sdkAgentId: PAR_SUB_SUB },
      // PreToolUse for hook-synthetic tools precedes the tool_use; toolCallId stays empty.
      { agent: PAR_SUB_MAIN, seq: 4, case: 'thought', text: /^Count the direct entries in th/ },
      { agent: PAR_SUB_MAIN, seq: 5, case: 'progress', summary: '', lastTool: 'Bash' },
      { agent: PAR_SUB_MAIN, seq: 6, case: 'hook', name: 'PreToolUse', category: HookCategory.TOOL, toolCallId: 'call_51e00las', toolName: 'Bash', sdkAgentId: PAR_SUB_MAIN },
      { agent: PAR_SUB_MAIN, seq: 7, case: 'toolStarted', toolCallId: 'call_51e00las', name: 'Bash' },
      { agent: PAR_SUB_MAIN, seq: 8, case: 'hook', name: 'PostToolUse', category: HookCategory.TOOL, toolCallId: 'call_51e00las', toolName: 'Bash', sdkAgentId: PAR_SUB_MAIN },
      { agent: PAR_SUB_MAIN, seq: 9, case: 'toolFinished', toolCallId: 'call_51e00las', status: ToolStatus.SUCCEEDED, error: '' },
      { agent: PAR_SUB_MAIN, seq: 10, case: 'hook', name: 'PostToolBatch', category: HookCategory.TOOL, toolCallId: '', toolName: '', sdkAgentId: PAR_SUB_MAIN },
      { agent: PAR_SUB_SUB, seq: 4, case: 'thought', text: /^The task is as follows: Count / },
      { agent: PAR_SUB_SUB, seq: 5, case: 'progress', summary: '', lastTool: 'Bash' },
      { agent: PAR_SUB_SUB, seq: 6, case: 'hook', name: 'PreToolUse', category: HookCategory.TOOL, toolCallId: 'call_1pta1qeh', toolName: 'Bash', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_SUB, seq: 7, case: 'toolStarted', toolCallId: 'call_1pta1qeh', name: 'Bash' },
      { agent: PAR_SUB_SUB, seq: 8, case: 'hook', name: 'PostToolUse', category: HookCategory.TOOL, toolCallId: 'call_1pta1qeh', toolName: 'Bash', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_SUB, seq: 9, case: 'toolFinished', toolCallId: 'call_1pta1qeh', status: ToolStatus.SUCCEEDED, error: '' },
      { agent: PAR_SUB_SUB, seq: 10, case: 'hook', name: 'PostToolBatch', category: HookCategory.TOOL, toolCallId: '', toolName: '', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_MAIN, seq: 11, case: 'thought', text: /^I'm going to write 4 to count\./ },
      { agent: PAR_SUB_MAIN, seq: 12, case: 'progress', summary: '', lastTool: 'Write' },
      { agent: PAR_SUB_MAIN, seq: 13, case: 'toolStarted', toolCallId: 'call_ypde8pte', name: 'Write' },
      { agent: PAR_SUB_MAIN, seq: 14, case: 'hook', name: 'PreToolUse', category: HookCategory.TOOL, toolCallId: 'call_ypde8pte', toolName: 'Write', sdkAgentId: PAR_SUB_MAIN },
      { agent: PAR_SUB_MAIN, seq: 15, case: 'hook', name: 'PermissionRequest', category: HookCategory.PERMISSION, toolCallId: 'call_ypde8pte', toolName: 'Write', sdkAgentId: PAR_SUB_MAIN },
      { agent: PAR_SUB_MAIN, seq: 16, case: 'hook', name: 'PostToolUse', category: HookCategory.TOOL, toolCallId: 'call_ypde8pte', toolName: 'Write', sdkAgentId: PAR_SUB_MAIN },
      { agent: PAR_SUB_MAIN, seq: 17, case: 'toolFinished', toolCallId: 'call_ypde8pte', status: ToolStatus.SUCCEEDED, error: '' },
      { agent: PAR_SUB_MAIN, seq: 18, case: 'hook', name: 'PostToolBatch', category: HookCategory.TOOL, toolCallId: '', toolName: '', sdkAgentId: PAR_SUB_MAIN },
      { agent: PAR_SUB_SUB, seq: 11, case: 'thought', text: /^There are 2 files, d\.txt and e/ },
      { agent: PAR_SUB_SUB, seq: 12, case: 'progress', summary: '', lastTool: 'Write' },
      { agent: PAR_SUB_SUB, seq: 13, case: 'toolStarted', toolCallId: 'call_ffrusom4', name: 'Write' },
      { agent: PAR_SUB_SUB, seq: 14, case: 'hook', name: 'PreToolUse', category: HookCategory.TOOL, toolCallId: 'call_ffrusom4', toolName: 'Write', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_SUB, seq: 15, case: 'toolFinished', toolCallId: 'call_ffrusom4', ...DENIED },
      { agent: PAR_SUB_SUB, seq: 16, case: 'hook', name: 'PermissionRequest', category: HookCategory.PERMISSION, toolCallId: 'call_ffrusom4', toolName: 'Write', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_SUB, seq: 17, case: 'hook', name: 'PostToolBatch', category: HookCategory.TOOL, toolCallId: '', toolName: '', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_MAIN, seq: 19, case: 'thought', text: /^Reply with only the number\./ },
      { agent: PAR_SUB_MAIN, seq: 20, case: 'message', text: '4' },
      { agent: PAR_SUB_MAIN, seq: 21, case: 'hook', name: 'SubagentStop', category: HookCategory.SUBAGENT, toolCallId: '', toolName: '', sdkAgentId: PAR_SUB_MAIN },
      { agent: PAR_SUB_MAIN, seq: 22, case: 'agentFinished', state: AgentState.STOPPED, error: '' },
      { agent: MAIN, seq: 12, case: 'hook', name: 'PostToolUse', category: HookCategory.TOOL, toolCallId: 'call_69tszsx4', toolName: 'Agent', sdkAgentId: '' },
      { agent: MAIN, seq: 13, case: 'toolFinished', toolCallId: 'call_69tszsx4', status: ToolStatus.SUCCEEDED, error: '' },
      { agent: PAR_SUB_SUB, seq: 18, case: 'thought', text: /^Writing to sub\/count\.txt was r/ },
      { agent: PAR_SUB_SUB, seq: 19, case: 'progress', summary: '', lastTool: 'Bash' },
      { agent: PAR_SUB_SUB, seq: 20, case: 'hook', name: 'PreToolUse', category: HookCategory.TOOL, toolCallId: 'call_6ps7ekvn', toolName: 'Bash', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_SUB, seq: 21, case: 'toolStarted', toolCallId: 'call_6ps7ekvn', name: 'Bash' },
      { agent: PAR_SUB_SUB, seq: 22, case: 'hook', name: 'PostToolUse', category: HookCategory.TOOL, toolCallId: 'call_6ps7ekvn', toolName: 'Bash', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_SUB, seq: 23, case: 'toolFinished', toolCallId: 'call_6ps7ekvn', status: ToolStatus.SUCCEEDED, error: '' },
      { agent: PAR_SUB_SUB, seq: 24, case: 'hook', name: 'PostToolBatch', category: HookCategory.TOOL, toolCallId: '', toolName: '', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_SUB, seq: 25, case: 'thought', text: /^So, the sub directory contains/ },
      { agent: PAR_SUB_SUB, seq: 26, case: 'progress', summary: '', lastTool: 'Bash' },
      { agent: PAR_SUB_SUB, seq: 27, case: 'hook', name: 'PreToolUse', category: HookCategory.TOOL, toolCallId: 'call_8067daw5', toolName: 'Bash', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_SUB, seq: 28, case: 'toolStarted', toolCallId: 'call_8067daw5', name: 'Bash' },
      { agent: PAR_SUB_SUB, seq: 29, case: 'hook', name: 'PostToolUse', category: HookCategory.TOOL, toolCallId: 'call_8067daw5', toolName: 'Bash', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_SUB, seq: 30, case: 'toolFinished', toolCallId: 'call_8067daw5', status: ToolStatus.SUCCEEDED, error: '' },
      { agent: PAR_SUB_SUB, seq: 31, case: 'hook', name: 'PostToolBatch', category: HookCategory.TOOL, toolCallId: '', toolName: '', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_SUB, seq: 32, case: 'thought', text: /^The parent's count\.txt contain/ },
      { agent: PAR_SUB_SUB, seq: 33, case: 'progress', summary: '', lastTool: 'Write' },
      { agent: PAR_SUB_SUB, seq: 34, case: 'toolStarted', toolCallId: 'call_06gbpu2z', name: 'Write' },
      { agent: PAR_SUB_SUB, seq: 35, case: 'hook', name: 'PreToolUse', category: HookCategory.TOOL, toolCallId: 'call_06gbpu2z', toolName: 'Write', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_SUB, seq: 36, case: 'toolFinished', toolCallId: 'call_06gbpu2z', ...DENIED },
      { agent: PAR_SUB_SUB, seq: 37, case: 'hook', name: 'PermissionRequest', category: HookCategory.PERMISSION, toolCallId: 'call_06gbpu2z', toolName: 'Write', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_SUB, seq: 38, case: 'hook', name: 'PostToolBatch', category: HookCategory.TOOL, toolCallId: '', toolName: '', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_SUB, seq: 39, case: 'thought', text: /^The write was rejected again b/ },
      { agent: PAR_SUB_SUB, seq: 40, case: 'message', text: /^I counted the direct entries/ },
      { agent: PAR_SUB_SUB, seq: 41, case: 'hook', name: 'SubagentStop', category: HookCategory.SUBAGENT, toolCallId: '', toolName: '', sdkAgentId: PAR_SUB_SUB },
      { agent: PAR_SUB_SUB, seq: 42, case: 'agentFinished', state: AgentState.STOPPED, error: '' },
      { agent: MAIN, seq: 14, case: 'hook', name: 'PostToolUse', category: HookCategory.TOOL, toolCallId: 'call_vdi15our', toolName: 'Agent', sdkAgentId: '' },
      { agent: MAIN, seq: 15, case: 'toolFinished', toolCallId: 'call_vdi15our', status: ToolStatus.SUCCEEDED, error: '' },
      { agent: MAIN, seq: 16, case: 'hook', name: 'PostToolBatch', category: HookCategory.TOOL, toolCallId: '', toolName: '', sdkAgentId: '' },
      { agent: MAIN, seq: 17, case: 'thought', text: /^I'm noticing the first agent f/ },
      { agent: MAIN, seq: 18, case: 'message', text: /^Both sub-agents finished/ },
      { agent: MAIN, seq: 19, case: 'hook', name: 'Stop', category: HookCategory.TURN, toolCallId: '', toolName: '', sdkAgentId: '' },
      { agent: MAIN, seq: 20, case: 'turnCompleted', turnId: 'turn-1', promptId: PROMPT_ID, success: true, error: '' },
      { agent: MAIN, seq: 21, case: 'usage', inputTokens: 16813n, outputTokens: 3022n, cacheReadTokens: 31030n, cacheWriteTokens: 0n, costUsd: 0.17512999999999998, model: 'qwen3.8:27b', turnId: 'turn-1' },
      { agent: MAIN, seq: 22, case: 'stateChanged', state: AgentState.IDLE, activity: Activity.UNSPECIFIED, reason: '' },
    ];
    expectSequence(events, a);
    assertSeqLanes(events);
    assertToolPairs(events);
    assertParents(events);
    expect(projectSnapshot(mapper.snapshot('parallel'), shift)).toEqual([
      { agentId: MAIN, parentAgentId: '', name: 'main', background: false, state: AgentState.IDLE, lastSeq: 22n, sessionId: '511664b0-71c0-466c-b616-70110363a469', toolsInFlight: 0, cwd: '$PROTO/claude/work-eY5BSe' },
      { agentId: PAR_SUB_MAIN, parentAgentId: MAIN, name: 'counter', background: false, state: AgentState.STOPPED, lastSeq: 22n, sessionId: '', toolsInFlight: 0, cwd: '' },
      { agentId: PAR_SUB_SUB, parentAgentId: MAIN, name: 'counter', background: false, state: AgentState.STOPPED, lastSeq: 42n, sessionId: '', toolsInFlight: 0, cwd: '' },
    ]);
  });
});

describe('Mapper units', () => {
  function sessionWithInFlightTool(mapper: Mapper) {
    mapper.message(init());
    mapper.message(assistantText('thinking...'));
    mapper.message(assistantToolUse('t1', 'Bash', { command: 'ls' }));
  }

  describe('denied()', () => {
    it('finishes the tool as DENIED exactly once', () => {
      const mapper = makeMapper();
      sessionWithInFlightTool(mapper);
      const [e] = mapper.denied('t1', 'not allowed');
      expect(e.agentId).toBe(MAIN);
      const v = kind<ToolFinished>(e, 'toolFinished');
      expect(v.toolCallId).toBe('t1');
      expect(v.status).toBe(ToolStatus.DENIED);
      expect(v.error).toBe('not allowed');
      expect(mapper.denied('t1', 'again')).toEqual([]);
      // A later tool_result for the denied tool must not finish it a second time.
      expect(mapper.message(toolResult('t1'))).toEqual([]);
    });

    it('ignores denials for unknown tool ids', () => {
      const mapper = makeMapper();
      mapper.message(init());
      expect(mapper.denied('ghost', 'nope')).toEqual([]);
    });
  });

  describe('secret redaction', () => {
    it('replaces every occurrence of each secret in hook payloads', () => {
      const mapper = makeMapper({ secrets: ['sk-live-abc123', 'Bearer xyz789'] });
      const [e] = primed(mapper).hook({
        hook_event_name: 'PreToolUse',
        tool_name: 'Bash',
        command: 'curl -H "Authorization: Bearer xyz789" https://example.com',
        note: 'key sk-live-abc123 again sk-live-abc123',
      });
      const h = kind<Hook>(e, 'hook');
      expect(h.truncated).toBe(false);
      expect(h.payloadJson).not.toContain('sk-live-abc123');
      expect(h.payloadJson).not.toContain('Bearer xyz789');
      expect(h.payloadJson.split('[redacted]').length - 1).toBe(3);
      expect(h.payloadJson).toContain('"command":"curl -H \\"Authorization: [redacted]\\" https://example.com"');
      expect(h.payloadJson).toContain('"note":"key [redacted] again [redacted]"');
    });

    it('redacts before truncating, so secrets inside the cut window never leak', () => {
      const mapper = makeMapper({ secrets: ['topsecret'] });
      const [e] = primed(mapper).hook({
        hook_event_name: 'PostToolUse',
        head: 'h'.repeat(60 * 1024),
        secret: 'topsecret',
        tail: 't'.repeat(70 * 1024),
      });
      const h = kind<Hook>(e, 'hook');
      expect(h.truncated).toBe(true);
      expect(Buffer.byteLength(h.payloadJson, 'utf8')).toBeLessThanOrEqual(MAX_PAYLOAD_BYTES);
      expect(h.payloadJson).toContain('[redacted]');
      expect(h.payloadJson).not.toContain('topsecret');
    });

    it('redacts a secret that JSON escapes', () => {
      const secret = 'pa"ss\\word';
      const mapper = makeMapper({ secrets: [secret] });
      const [e] = primed(mapper).hook({ hook_event_name: 'PostToolUse', env: `TOKEN=${secret}` });
      const h = kind<Hook>(e, 'hook');
      expect(h.payloadJson).toContain('"env":"TOKEN=[redacted]"');
      expect(h.payloadJson).not.toContain('word');
    });

    it('leaves payloads alone when no secrets are configured', () => {
      const mapper = makeMapper();
      const [e] = primed(mapper).hook({ hook_event_name: 'PostToolUse', data: 'sk-live-abc123' });
      expect(kind<Hook>(e, 'hook').payloadJson).toContain('sk-live-abc123');
    });
  });

  describe('payload truncation', () => {
    it('caps a 70 KiB payload at 64 KiB and flags it', () => {
      const mapper = makeMapper();
      const [e] = primed(mapper).hook({ hook_event_name: 'PostToolUse', data: 'x'.repeat(70 * 1024) });
      const h = kind<Hook>(e, 'hook');
      expect(h.truncated).toBe(true);
      expect(Buffer.byteLength(h.payloadJson, 'utf8')).toBe(MAX_PAYLOAD_BYTES);
      expect(h.payloadJson.endsWith('xxx')).toBe(true);
    });

    it('does not split a codepoint at the cut', () => {
      const mapper = makeMapper();
      const [e] = primed(mapper).hook({ hook_event_name: 'PostToolUse', data: 'é'.repeat(100 * 1024) });
      const h = kind<Hook>(e, 'hook');
      expect(h.truncated).toBe(true);
      const bytes = Buffer.byteLength(h.payloadJson, 'utf8');
      expect(bytes).toBeGreaterThan(65_000);
      expect(bytes).toBeLessThanOrEqual(MAX_PAYLOAD_BYTES);
      // ASCII JSON prefix followed by whole é codepoints only: a torn UTF-8
      // sequence would contain a stray 0x80 byte and fail this match.
      expect(h.payloadJson).toMatch(/^[\u0000-\u007f]*é*$/);
      expect(h.payloadJson.endsWith('é')).toBe(true);
    });
  });

  describe('inputSummary', () => {
    it('is the JSON of the input when short', () => {
      const mapper = makeMapper();
      mapper.message(init());
      const [, , e] = mapper.message(assistantToolUse('t1', 'Bash', { command: 'ls' }));
      expect(kind<ToolStarted>(e, 'toolStarted').inputSummary).toBe('{"command":"ls"}');
    });

    it('caps long inputs at 500 characters, marker included', () => {
      const mapper = makeMapper();
      mapper.message(init());
      const [, , e] = mapper.message(assistantToolUse('t1', 'Bash', { command: 'x'.repeat(600) }));
      const sum = kind<ToolStarted>(e, 'toolStarted').inputSummary;
      expect(sum.length).toBe(500);
      expect(sum.endsWith('...')).toBe(true);
      expect(sum).toContain('"command":"xxxx');
    });
  });

  describe('hook categories', () => {
    const cases: Array<[string, HookCategory]> = [
      ['SessionStart', HookCategory.SESSION],
      ['SessionEnd', HookCategory.SESSION],
      ['UserPromptSubmit', HookCategory.TURN],
      ['Stop', HookCategory.TURN],
      ['StopFailure', HookCategory.TURN],
      ['PreToolUse', HookCategory.TOOL],
      ['PostToolUse', HookCategory.TOOL],
      ['PostToolUseFailure', HookCategory.TOOL],
      ['PostToolBatch', HookCategory.TOOL],
      ['PermissionRequest', HookCategory.PERMISSION],
      ['PermissionDenied', HookCategory.PERMISSION],
      ['SubagentStart', HookCategory.SUBAGENT],
      ['SubagentStop', HookCategory.SUBAGENT],
      ['PreCompact', HookCategory.COMPACTION],
      ['PostCompact', HookCategory.COMPACTION],
      ['TaskCreated', HookCategory.TASK],
      ['TaskCompleted', HookCategory.TASK],
      ['TeammateIdle', HookCategory.TASK],
      ['TaskSomethingNew', HookCategory.TASK],
      ['CwdChanged', HookCategory.WORKSPACE],
      ['WorktreeCreate', HookCategory.WORKSPACE],
      ['WorktreeRemove', HookCategory.WORKSPACE],
      ['Notification', HookCategory.NOTIFICATION],
      ['ModelSwitched', HookCategory.OTHER],
    ];

    it('maps every known hook name to a category', () => {
      const mapper = makeMapper();
      for (const [name, want] of cases) {
        // A hook with a typed event emits it before the Hook; the hook is
        // always the last event of the batch.
        const evs = mapper.hook({ hook_event_name: name });
        const e = evs[evs.length - 1];
        const h = kind<Hook>(e, 'hook');
        expect(h.name, name).toBe(name);
        expect(h.category, name).toBe(want);
        expect(h.source, name).toBe(HookSource.HOOK);
        expect(h.error, name).toBe('');
      }
    });

    it('sends no Hook for an empty hook name (invalid content in the contract)', () => {
      const mapper = primed(makeMapper());
      expect(mapper.hook({ hook_event_name: '' })).toEqual([]);
    });

    it('PreCompact/PostCompact send Compaction before the raw Hook and set the snapshot activity', () => {
      const mapper = primed(makeMapper());
      const pre = mapper.hook({ hook_event_name: 'PreCompact', trigger: 'auto', custom_instructions: null });
      expect(pre.map((e) => e.kind.case)).toEqual(['compaction', 'hook']);
      expect(kind<Compaction>(pre[0], 'compaction')).toMatchObject({ phase: CompactionPhase.STARTED, trigger: CompactionTrigger.AUTO });
      expect(kind<Hook>(pre[1], 'hook').name).toBe('PreCompact');
      expect(mapper.snapshot('r').agents[0]).toMatchObject({ state: AgentState.WORKING, activity: Activity.COMPACTING });
      const post = mapper.hook({ hook_event_name: 'PostCompact', trigger: 'manual', compact_summary: 's' });
      expect(post.map((e) => e.kind.case)).toEqual(['compaction', 'hook']);
      expect(kind<Compaction>(post[0], 'compaction')).toMatchObject({ phase: CompactionPhase.FINISHED, trigger: CompactionTrigger.MANUAL });
      expect(mapper.snapshot('r').agents[0]).toMatchObject({ state: AgentState.WORKING, activity: Activity.UNSPECIFIED });
    });

    it('a Compaction with no known trigger says UNSPECIFIED', () => {
      const mapper = primed(makeMapper());
      const [ev] = mapper.hook({ hook_event_name: 'PreCompact', trigger: 'sometimes' });
      expect(kind<Compaction>(ev, 'compaction').trigger).toBe(CompactionTrigger.UNSPECIFIED);
    });

    it('CwdChanged sends WorkspaceChanged with new_cwd, once per change', () => {
      const mapper = primed(makeMapper());
      const evs = mapper.hook({ hook_event_name: 'CwdChanged', old_cwd: '/a', new_cwd: '/b' });
      expect(evs.map((e) => e.kind.case)).toEqual(['workspaceChanged', 'hook']);
      expect(kind<WorkspaceChanged>(evs[0], 'workspaceChanged')).toMatchObject({ cwd: '/b', worktreePath: '', worktreeRemoved: false });
      expect(mapper.hook({ hook_event_name: 'CwdChanged', old_cwd: '/b', new_cwd: '/b' }).map((e) => e.kind.case)).toEqual(['hook']);
      expect(mapper.hook({ hook_event_name: 'CwdChanged', old_cwd: '/b' }).map((e) => e.kind.case)).toEqual(['hook']);
      expect(mapper.snapshot('r').agents[0]).toMatchObject({ cwd: '/b', worktreePath: '' });
    });

    it("system/init's cwd is main's first WorkspaceChanged; a repeated init sends nothing", () => {
      const mapper = makeMapper();
      const first = mapper.message({ type: 'system', subtype: 'init', session_id: 's', cwd: '/work' });
      expect(first.map((e) => e.kind.case)).toEqual(['agentStarted', 'workspaceChanged']);
      expect(kind<WorkspaceChanged>(first[1], 'workspaceChanged').cwd).toBe('/work');
      expect(mapper.message({ type: 'system', subtype: 'init', session_id: 's', cwd: '/work' })).toEqual([]);
    });

    it('a sub-agent CwdChanged belongs to the sub-agent', () => {
      const mapper = primed(makeMapper());
      mapper.message(assistantToolUse('call_a', 'Agent'));
      mapper.message(taskStarted('sub-1', 'call_a'));
      const [ev] = mapper.hook({ hook_event_name: 'CwdChanged', new_cwd: '/sub', agent_id: 'sub-1' });
      expect(ev.agentId).toBe('sub-1');
      const sub = mapper.snapshot('r').agents.find((a) => a.agentId === 'sub-1')!;
      expect(sub.cwd).toBe('/sub');
      expect(mapper.snapshot('r').agents[0].cwd).toBe('');
    });

    it('TaskCreated and TaskCompleted send TaskUpdated and build the snapshot task list', () => {
      const mapper = primed(makeMapper());
      const created = mapper.hook({ hook_event_name: 'TaskCreated', task_id: '1', task_subject: 'write tests' });
      expect(created.map((e) => e.kind.case)).toEqual(['taskUpdated', 'hook']);
      expect(kind<TaskUpdated>(created[0], 'taskUpdated')).toMatchObject({ taskId: '1', subject: 'write tests', status: TaskStatus.PENDING });
      mapper.hook({ hook_event_name: 'TaskCreated', task_id: '2', task_subject: 'ship' });
      const done = mapper.hook({ hook_event_name: 'TaskCompleted', task_id: '1', task_subject: '' });
      expect(kind<TaskUpdated>(done[0], 'taskUpdated')).toMatchObject({ taskId: '1', subject: '', status: TaskStatus.COMPLETED });
      expect(mapper.snapshot('r').agents[0].tasks.map((t) => ({ taskId: t.taskId, subject: t.subject, status: t.status }))).toEqual([
        { taskId: '1', subject: 'write tests', status: TaskStatus.COMPLETED },
        { taskId: '2', subject: 'ship', status: TaskStatus.PENDING },
      ]);
    });

    it('a Task hook with no task_id sends only the raw Hook', () => {
      const mapper = primed(makeMapper());
      expect(mapper.hook({ hook_event_name: 'TaskCompleted', task_subject: 'x' }).map((e) => e.kind.case)).toEqual(['hook']);
      expect(mapper.snapshot('r').agents[0].tasks).toEqual([]);
    });
  });

  describe('contract invariants', () => {
    it('announces main at seq 1 even when a hook arrives before system/init', () => {
      const mapper = makeMapper();
      const first = mapper.hook({ hook_event_name: 'UserPromptSubmit', session_id: 'sess-from-hook' });
      expect(first.map((e) => [e.agentId, Number(e.seq), e.kind.case])).toEqual([
        [MAIN, 1, 'agentStarted'],
        [MAIN, 2, 'hook'],
      ]);
      expect(kind<AgentStarted>(first[0], 'agentStarted').sessionId).toBe('sess-from-hook');
      // init after the fact neither re-announces nor reuses seq 1.
      expect(mapper.message(init('sess-from-hook'))).toEqual([]);
    });

    it('records a nested sub-agent under the sub-agent that issued its Agent call', () => {
      const mapper = primed(makeMapper());
      mapper.message(assistantToolUse('call_outer', 'Agent'));
      mapper.message(taskStarted('outer', 'call_outer', 'planner'));
      mapper.message({
        type: 'assistant',
        parent_tool_use_id: 'call_outer',
        message: { content: [{ type: 'tool_use', id: 'call_inner', name: 'Agent', input: {} }] },
      });
      const [started] = mapper.message(taskStarted('inner', 'call_inner', 'worker'));
      const v = kind<AgentStarted>(started, 'agentStarted');
      expect(started.agentId).toBe('inner');
      expect(v.parentAgentId).toBe('outer');
      expect(v.parentToolCallId).toBe('call_inner');
    });

    it('a repeated task_notification finishes the sub-agent once', () => {
      const mapper = primed(makeMapper());
      mapper.message(assistantToolUse('call_a', 'Agent'));
      mapper.message(taskStarted('sub', 'call_a', 'counter'));
      const note = { type: 'system', subtype: 'task_notification', task_id: 'sub', tool_use_id: 'call_a', status: 'completed', summary: '' };
      expect(mapper.message(note).map((e) => e.kind.case)).toEqual(['agentFinished']);
      expect(mapper.message(note)).toEqual([]);
    });

    it('task_progress maps to Progress on the sub-agent owning the task (IMM-2064)', () => {
      const mapper = primed(makeMapper());
      mapper.message(assistantToolUse('call_a', 'Agent'));
      mapper.message(taskStarted('sub', 'call_a', 'counter'));
      const evs = mapper.message({
        type: 'system',
        subtype: 'task_progress',
        task_id: 'sub',
        tool_use_id: 'call_a',
        description: 'count',
        usage: { total_tokens: 10, tool_uses: 1, duration_ms: 5 },
        last_tool_name: 'Bash',
        summary: 'counting the files',
      });
      expect(evs).toHaveLength(1);
      expect(evs[0].agentId).toBe('sub');
      const v = kind<Progress>(evs[0], 'progress');
      expect(v.summary).toBe('counting the files');
      expect(v.lastTool).toBe('Bash');
      // Missing summary and last_tool_name map to ''.
      const bare = mapper.message({ type: 'system', subtype: 'task_progress', task_id: 'sub', tool_use_id: 'call_a' });
      expect(bare).toHaveLength(1);
      expect(bare[0].agentId).toBe('sub');
      const b = kind<Progress>(bare[0], 'progress');
      expect(b.summary).toBe('');
      expect(b.lastTool).toBe('');
    });

    it('task_progress for an unknown, main or finished task maps to nothing (IMM-2064)', () => {
      const mapper = primed(makeMapper());
      const progress = (task_id: string) => ({
        type: 'system',
        subtype: 'task_progress',
        task_id,
        last_tool_name: 'Bash',
        summary: 'busy',
      });
      expect(mapper.message(progress('nobody'))).toEqual([]);
      expect(mapper.message(progress(''))).toEqual([]);
      expect(mapper.message(progress('main'))).toEqual([]);
      mapper.message(assistantToolUse('call_a', 'Agent'));
      mapper.message(taskStarted('sub', 'call_a', 'counter'));
      mapper.message({ type: 'system', subtype: 'task_notification', task_id: 'sub', tool_use_id: 'call_a', status: 'completed', summary: '' });
      expect(mapper.message(progress('sub'))).toEqual([]);
    });

    it('requires_action then running returns main to WORKING', () => {
      const mapper = primed(makeMapper());
      mapper.message(assistantToolUse('t1', 'Write'));
      const ask = mapper.message({ type: 'system', subtype: 'session_state_changed', state: 'requires_action' });
      expect(kind<StateChanged>(ask[0], 'stateChanged').state).toBe(AgentState.AWAITING_PERMISSION);
      const run = mapper.message({ type: 'system', subtype: 'session_state_changed', state: 'running' });
      expect(run).toHaveLength(1);
      expect(kind<StateChanged>(run[0], 'stateChanged').state).toBe(AgentState.WORKING);
      // running with no permission pending says nothing.
      expect(mapper.message({ type: 'system', subtype: 'session_state_changed', state: 'running' })).toEqual([]);
    });

    it('a prompt that fails before any assistant message still gets its turn', () => {
      const mapper = primed(makeMapper());
      const uuid = mapper.promptSent('p-err');
      // The CLI echoes the prompt's uuid on an error result too (SDKResultError.user_message_uuid).
      const evs = mapper.message({ type: 'result', subtype: 'error_during_execution', is_error: true, result: 'boom', user_message_uuid: uuid });
      expect(evs.map((e) => e.kind.case)).toEqual(['promptConsumed', 'turnStarted', 'stateChanged', 'turnCompleted', 'stateChanged']);
      const done = kind<TurnCompleted>(evs[3], 'turnCompleted');
      expect(done.promptId).toBe('p-err');
      expect(done.success).toBe(false);
      expect(done.error).toBe('boom');
      expect(kind<StateChanged>(evs[4], 'stateChanged').state).toBe(AgentState.IDLE);
    });
  });

  describe('usage', () => {
    type Totals = { inputTokens: number; outputTokens: number; cacheReadInputTokens: number; cacheCreationInputTokens: number; costUSD: number };
    function totals(input: number, output: number, cacheRead: number, cacheWrite: number, cost: number): Totals {
      return { inputTokens: input, outputTokens: output, cacheReadInputTokens: cacheRead, cacheCreationInputTokens: cacheWrite, costUSD: cost };
    }
    /** One turn ending in a result whose modelUsage is the given cumulative totals. */
    function turn(mapper: Mapper, modelUsage: Record<string, Totals> | undefined, usage?: Record<string, number>, totalCost?: number) {
      mapper.message(assistantText('working'));
      const cost = totalCost ?? Object.values(modelUsage ?? {}).reduce((sum, t) => sum + t.costUSD, 0);
      const evs = mapper.message({ type: 'result', is_error: false, result: 'ok', total_cost_usd: cost, usage: usage ?? { input_tokens: 1, output_tokens: 1, cache_read_input_tokens: 0, cache_creation_input_tokens: 0 }, modelUsage });
      return evs.filter((e) => e.kind.case === 'usage').map((e) => {
        const u = e.kind.value as Usage;
        expect(e.agentId).toBe(MAIN);
        return { model: u.model, turnId: u.turnId, input: u.inputTokens, output: u.outputTokens, cacheRead: u.cacheReadTokens, cacheWrite: u.cacheWriteTokens, cost: u.costUsd };
      });
    }

    it('reports each turn as the growth of the cumulative totals, not the totals', () => {
      const mapper = primed(makeMapper());
      expect(turn(mapper, { m: totals(100, 10, 50, 5, 0.25) })).toEqual([
        { model: 'm', turnId: 'turn-1', input: 100n, output: 10n, cacheRead: 50n, cacheWrite: 5n, cost: 0.25 },
      ]);
      expect(turn(mapper, { m: totals(130, 25, 250, 9, 0.375) })).toEqual([
        { model: 'm', turnId: 'turn-2', input: 30n, output: 15n, cacheRead: 200n, cacheWrite: 4n, cost: 0.125 },
      ]);
    });

    it('sends one Usage per model, only for the models the turn used', () => {
      const mapper = primed(makeMapper());
      expect(turn(mapper, { main: totals(100, 10, 0, 0, 0.5), sub: totals(40, 4, 0, 0, 0.25) })).toEqual([
        { model: 'main', turnId: 'turn-1', input: 100n, output: 10n, cacheRead: 0n, cacheWrite: 0n, cost: 0.5 },
        { model: 'sub', turnId: 'turn-1', input: 40n, output: 4n, cacheRead: 0n, cacheWrite: 0n, cost: 0.25 },
      ]);
      expect(turn(mapper, { main: totals(150, 20, 0, 0, 0.75), sub: totals(40, 4, 0, 0, 0.25) })).toEqual([
        { model: 'main', turnId: 'turn-2', input: 50n, output: 10n, cacheRead: 0n, cacheWrite: 0n, cost: 0.25 },
      ]);
    });

    it('starts a new baseline when the totals go down (a mid-session /clear)', () => {
      const mapper = primed(makeMapper());
      turn(mapper, { m: totals(100, 10, 0, 0, 0.5) });
      expect(turn(mapper, { m: totals(20, 2, 0, 0, 0.125) })).toEqual([
        { model: 'm', turnId: 'turn-2', input: 20n, output: 2n, cacheRead: 0n, cacheWrite: 0n, cost: 0.125 },
      ]);
    });

    it('a zeroed result sends nothing and keeps the baseline', () => {
      const mapper = primed(makeMapper());
      turn(mapper, { m: totals(100, 10, 0, 0, 0.5) });
      expect(turn(mapper, { m: totals(0, 0, 0, 0, 0) })).toEqual([]);
      expect(turn(mapper, { m: totals(110, 12, 0, 0, 0.625) })).toEqual([
        { model: 'm', turnId: 'turn-3', input: 10n, output: 2n, cacheRead: 0n, cacheWrite: 0n, cost: 0.125 },
      ]);
    });

    it('the first result of a resumed session sends result.usage with no cost', () => {
      const mapper = primed(makeMapper({ resumed: true }));
      const usage = { input_tokens: 7, output_tokens: 3, cache_read_input_tokens: 90, cache_creation_input_tokens: 1 };
      expect(turn(mapper, { m: totals(5000, 500, 0, 0, 2.5) }, usage)).toEqual([
        { model: 'm', turnId: 'turn-1', input: 7n, output: 3n, cacheRead: 90n, cacheWrite: 1n, cost: 0 },
      ]);
      expect(turn(mapper, { m: totals(5010, 504, 0, 0, 2.625) })).toEqual([
        { model: 'm', turnId: 'turn-2', input: 10n, output: 4n, cacheRead: 0n, cacheWrite: 0n, cost: 0.125 },
      ]);
    });

    it('without modelUsage sends result.usage with the growth of total_cost_usd', () => {
      const mapper = primed(makeMapper());
      const usage = { input_tokens: 7, output_tokens: 3, cache_read_input_tokens: 0, cache_creation_input_tokens: 0 };
      expect(turn(mapper, undefined, usage, 0.5)).toEqual([
        { model: '', turnId: 'turn-1', input: 7n, output: 3n, cacheRead: 0n, cacheWrite: 0n, cost: 0.5 },
      ]);
      expect(turn(mapper, undefined, usage, 0.75)).toEqual([
        { model: '', turnId: 'turn-2', input: 7n, output: 3n, cacheRead: 0n, cacheWrite: 0n, cost: 0.25 },
      ]);
    });
  });

  describe('state and turn lifecycle', () => {
    it('suppresses a repeated init', () => {
      const mapper = makeMapper();
      expect(mapper.message(init('s1'))).toHaveLength(1);
      expect(mapper.message(init('s2'))).toEqual([]);
    });

    it('result completes the open turn, then ignores further results', () => {
      const mapper = makeMapper();
      mapper.message(init());
      mapper.message(assistantText('hello'));
      const done = mapper.message({ type: 'result', is_error: false, result: 'ok' });
      expect(done).toHaveLength(2);
      expect(kind<TurnCompleted>(done[0], 'turnCompleted').success).toBe(true);
      expect(kind<StateChanged>(done[1], 'stateChanged').state).toBe(AgentState.IDLE);
      expect(mapper.message({ type: 'result', is_error: false, result: 'ok' })).toEqual([]);
    });

    it('reports failure for error results', () => {
      const mapper = makeMapper();
      mapper.message(init());
      mapper.message(assistantText('hello'));
      const [done] = mapper.message({ type: 'result', is_error: true, result: 'boom' });
      const v = kind<TurnCompleted>(done, 'turnCompleted');
      expect(v.success).toBe(false);
      expect(v.error).toBe('boom');
    });

    it("reads an SDKResultError's reason from its errors list", () => {
      const mapper = makeMapper();
      mapper.message(init());
      mapper.message(assistantText('hello'));
      const [done] = mapper.message({ type: 'result', subtype: 'error_during_execution', is_error: true, errors: ['first', 'second'] });
      const v = kind<TurnCompleted>(done, 'turnCompleted');
      expect(v.success).toBe(false);
      expect(v.error).toBe('first; second');
    });

    it("redacts a secret out of a failed turn's error, structured or not", () => {
      for (const structured of [false, true]) {
        const mapper = makeMapper({ secrets: ['sk-live-abc123'] });
        mapper.message(init());
        mapper.promptSent('p1', structured);
        mapper.message(assistantText('hello'));
        const [done] = mapper.message({ type: 'result', subtype: 'error_during_execution', is_error: true, errors: ['key sk-live-abc123 refused'] });
        expect(kind<TurnCompleted>(done, 'turnCompleted').error).toBe('key [redacted] refused');
      }
    });

    it('maps is_error tool results to ERRORED', () => {
      const mapper = makeMapper();
      sessionWithInFlightTool(mapper);
      const [e] = mapper.message(toolResult('t1', true));
      const v = kind<ToolFinished>(e, 'toolFinished');
      expect(v.status).toBe(ToolStatus.ERRORED);
      expect(v.error).toBe('');
    });

    it('names the turn from promptSent and consumes it', () => {
      const mapper = makeMapper();
      mapper.message(init());
      const uuid = mapper.promptSent('prompt-42');
      const first = mapper.message(stamped(assistantText('hello'), uuid));
      // The stamp is the first word of it (no echo here), so it says so (IMM-2209).
      expect(first[0]!.kind.case).toBe('promptConsumed');
      expect(kind<TurnStarted>(first[1], 'turnStarted').promptId).toBe('prompt-42');
      mapper.message(stamped({ type: 'result', is_error: false, result: 'ok' }, uuid));
      const second = mapper.message(assistantText('again'));
      expect(kind<TurnStarted>(second[0], 'turnStarted').promptId).toBe('');
    });

    it('a failed task_notification finishes the sub-agent as FAILED', () => {
      const mapper = makeMapper();
      sessionWithInFlightTool(mapper);
      mapper.message(taskStarted('sub-1', 't1', 'worker'));
      const [e] = mapper.message({
        type: 'system',
        subtype: 'task_notification',
        task_id: 'sub-1',
        status: 'failed',
        summary: 'it broke',
      });
      const v = kind<AgentFinished>(e, 'agentFinished');
      expect(v.state).toBe(AgentState.FAILED);
      expect(v.error).toBe('it broke');
    });
  });

  describe('background tasks that are not sub-agents (IMM-2583)', () => {
    const note = (task_id: string) => ({ type: 'system', subtype: 'task_notification', task_id, tool_use_id: 't1', status: 'completed', summary: 'done' });

    it('a local_bash task starts, progresses and finishes with no agent events', () => {
      const mapper = makeMapper();
      sessionWithInFlightTool(mapper);
      const started = mapper.message({ ...taskStarted('bof55z36u', 't1', ''), task_type: 'local_bash', is_backgrounded: true });
      expect(started).toEqual([]);
      expect(mapper.message({ type: 'system', subtype: 'task_progress', task_id: 'bof55z36u', summary: 's' })).toEqual([]);
      expect(mapper.message(note('bof55z36u'))).toEqual([]);
    });

    it('a local_agent task is still a sub-agent, and its failure still shows', () => {
      const mapper = makeMapper();
      sessionWithInFlightTool(mapper);
      const started = mapper.message({ ...taskStarted('sub-1', 't1', 'worker'), task_type: 'local_agent' });
      expect(started.map((e) => e.kind.case)).toEqual(['agentStarted', 'stateChanged']);
      const [fin] = mapper.message({ ...note('sub-1'), status: 'failed', summary: 'boom' });
      expect(kind<AgentFinished>(fin, 'agentFinished').state).toBe(AgentState.FAILED);
    });

    it('a task with no task_type (older CLI) stays a sub-agent', () => {
      const mapper = makeMapper();
      sessionWithInFlightTool(mapper);
      expect(mapper.message(taskStarted('sub-2', 't1', 'worker')).map((e) => e.kind.case)).toContain('agentStarted');
    });
  });

  describe('background_tasks_changed (IMM-2926)', () => {
    // The payload shape of the SDK's SDKBackgroundTasksChangedMessage and of the
    // structured.test.ts / fresh.test.ts fixtures: task_id, task_type,
    // description, and ambient on a watcher that is not activity.
    const changed = (...tasks: Array<Record<string, unknown>>) => ({ type: 'system', subtype: 'background_tasks_changed', tasks });
    const shell = (id: string, description = 'gh pr checks 594 --watch') => ({ task_id: id, run_id: `r-${id}`, task_type: 'local_bash', description });
    const tasksOf = (events: AgentEvent[]) => kind<BackgroundTasksChanged>(events.find((e) => e.kind.case === 'backgroundTasksChanged')!, 'backgroundTasksChanged').tasks;

    it('reports the live list on main, with its kind, description and first-seen time', () => {
      let clock = 1_700_000_000_000;
      const mapper = primed(makeMapper({ now: () => new Date(clock) }));
      const events = mapper.message(changed(shell('bf6x'), { task_id: 'mon1', task_type: 'monitor', description: 'tail -f build.log' }));
      expect(events).toHaveLength(1);
      expect(events[0]!.agentId).toBe(MAIN);
      const tasks = tasksOf(events);
      expect(tasks.map((t) => [t.taskId, t.kind, t.description])).toEqual([
        ['bf6x', BackgroundTaskKind.SHELL, 'gh pr checks 594 --watch'],
        ['mon1', BackgroundTaskKind.MONITOR, 'tail -f build.log'],
      ]);
      expect(Number(tasks[0]!.startedAt!.seconds)).toBe(1_700_000_000);
      // A later payload that keeps bf6x and adds a task keeps bf6x's start.
      clock += 60_000;
      const next = tasksOf(mapper.message(changed(shell('bf6x'), shell('bf7y'))));
      expect(next.map((t) => [t.taskId, Number(t.startedAt!.seconds)])).toEqual([
        ['bf6x', 1_700_000_000],
        ['bf7y', 1_700_000_060],
      ]);
    });

    it('names every task type', () => {
      const mapper = primed(makeMapper());
      const types = ['local_bash', 'monitor', 'local_agent', 'local_workflow', 'mcp_task', ''];
      const tasks = tasksOf(mapper.message(changed(...types.map((task_type, i) => ({ task_id: `t${i}`, task_type, description: 'd' })))));
      expect(tasks.map((t) => t.kind)).toEqual([
        BackgroundTaskKind.SHELL,
        BackgroundTaskKind.MONITOR,
        BackgroundTaskKind.AGENT,
        BackgroundTaskKind.WORKFLOW,
        BackgroundTaskKind.OTHER,
        BackgroundTaskKind.OTHER,
      ]);
    });

    it('leaves ambient tasks and entries with no id out', () => {
      const mapper = primed(makeMapper());
      const events = mapper.message(changed({ task_id: 'w', task_type: 'monitor', description: 'd', ambient: true }, { task_type: 'local_bash', description: 'no id' }, 'junk' as never));
      expect(events).toEqual([]);
      expect(tasksOf(mapper.message(changed({ task_id: 'w', task_type: 'monitor', description: 'd', ambient: true }, shell('a')))).map((t) => t.taskId)).toEqual(['a']);
    });

    it('sends nothing for a payload that leaves the list as it was, and the whole empty list when the last task ends', () => {
      const mapper = primed(makeMapper());
      expect(mapper.message(changed())).toEqual([]);
      expect(mapper.message(changed(shell('a')))).toHaveLength(1);
      expect(mapper.message(changed(shell('a')))).toEqual([]);
      // A changed description is a change.
      expect(tasksOf(mapper.message(changed(shell('a', 'other'))))[0]!.description).toBe('other');
      const cleared = mapper.message(changed());
      expect(cleared).toHaveLength(1);
      expect(tasksOf(cleared)).toEqual([]);
    });

    it('redacts secrets, collapses whitespace and cuts the description to 200 chars', () => {
      const mapper = primed(makeMapper({ secrets: ['sk-live-abc123'] }));
      const [t] = tasksOf(mapper.message(changed(shell('a', 'curl -H "x: sk-live-abc123"\n  http://h')))); 
      expect(t!.description).toBe('curl -H "x: [redacted]" http://h');
      const [long] = tasksOf(mapper.message(changed(shell('b', 'x'.repeat(500)))));
      expect(long!.description).toHaveLength(200);
      expect(long!.description.endsWith('...')).toBe(true);
    });

    it('cuts at a code point, never through a surrogate pair, and counts the 200 in code points', () => {
      const mapper = primed(makeMapper());
      // The cut keeps 197 code points: an emoji (2 UTF-16 units) as the 197th would be split by a unit slice.
      const text = 'x'.repeat(196) + '\u{1F600}' + 'y'.repeat(50);
      const [t] = tasksOf(mapper.message(changed(shell('a', text))));
      expect(t!.description).toBe('x'.repeat(196) + '\u{1F600}' + '...');
      expect(Array.from(t!.description)).toHaveLength(200);
      // Exactly 200 code points, some astral, is under the cap and kept whole.
      const exact = '\u{1F600}'.repeat(200);
      expect(tasksOf(mapper.message(changed(shell('b', exact))))[0]!.description).toBe(exact);
    });

    it('does not move any agent state, and starts no sub-agent for a shell task', () => {
      const mapper = primed(makeMapper());
      const events = mapper.message(changed(shell('a')));
      expect(events.map((e) => e.kind.case)).toEqual(['backgroundTasksChanged']);
    });

    it('backgroundTasksEnded clears the list once, and says nothing when none was reported', () => {
      let clock = 1_700_000_000_000;
      const mapper = primed(makeMapper({ now: () => new Date(clock) }));
      expect(mapper.backgroundTasksEnded()).toEqual([]);
      mapper.message(changed(shell('a')));
      expect(tasksOf(mapper.backgroundTasksEnded())).toEqual([]);
      expect(mapper.backgroundTasksEnded()).toEqual([]);
      // A task that comes back after the clear is a new one: it starts again, at the later time.
      clock += 120_000;
      const [again] = tasksOf(mapper.message(changed(shell('a'))));
      expect(Number(again!.startedAt!.seconds)).toBe(1_700_000_120);
    });

    it('the snapshot carries the live list on main only', () => {
      const mapper = primed(makeMapper());
      mapper.message(changed(shell('a')));
      const [main] = mapper.snapshot('r1').agents;
      expect(main!.backgroundTasks.map((t) => [t.taskId, t.kind])).toEqual([['a', BackgroundTaskKind.SHELL]]);
      mapper.message(changed());
      expect(mapper.snapshot('r2').agents[0]!.backgroundTasks).toEqual([]);
    });
  });

  describe('attribution', () => {
    it('routes hooks from a sub-agent to its stream and unknown ids to main', () => {
      const mapper = makeMapper();
      sessionWithInFlightTool(mapper);
      mapper.message(taskStarted('sub-1', 't1', 'worker'));
      const [sub] = mapper.hook({ hook_event_name: 'PreToolUse', agent_id: 'sub-1', tool_name: 'Bash' });
      expect(sub.agentId).toBe('sub-1');
      expect(kind<Hook>(sub, 'hook').sdkAgentId).toBe('sub-1');
      const [main] = mapper.hook({ hook_event_name: 'PreToolUse', agent_id: 'ghost', tool_name: 'Bash' });
      expect(main.agentId).toBe(MAIN);
    });

    it("takes the input's own tool_use_id, even before the tool_use is seen", () => {
      // In the captures a sub-agent's PreToolUse fires before the assistant
      // message carrying its tool_use; the hook must still name the call.
      const mapper = makeMapper();
      mapper.message(init());
      const [e] = mapper.hook({ hook_event_name: 'PreToolUse', tool_use_id: 'call_early', tool_name: 'Bash' });
      const h = kind<Hook>(e, 'hook');
      expect(h.toolCallId).toBe('call_early');
      expect(h.toolName).toBe('Bash');
    });

    it('falls back to the hook toolUseId parameter only for known tools', () => {
      const mapper = makeMapper();
      sessionWithInFlightTool(mapper);
      const [known] = mapper.hook({ hook_event_name: 'PreToolUse', tool_name: 'Bash' }, 't1');
      expect(kind<Hook>(known, 'hook').toolCallId).toBe('t1');
      const [unknown] = mapper.hook({ hook_event_name: 'PreToolUse', tool_name: 'Bash' }, 'hook-synthetic-999');
      expect(kind<Hook>(unknown, 'hook').toolCallId).toBe('');
    });
  });

  describe('snapshot', () => {
    it('reports agents, states, seqs and in-flight tools', () => {
      const mapper = makeMapper();
      mapper.message(init('snap-session'));
      mapper.message(assistantText('thinking...'));
      mapper.message(assistantToolUse('t1', 'Agent', { subagent_type: 'worker' }));
      mapper.message(taskStarted('sub-1', 't1', 'worker'));
      const subEvents = mapper.message(
        { ...assistantToolUse('t2', 'Bash', { command: 'ls' }), parent_tool_use_id: 't1' },
      );
      expect(subEvents[0].agentId).toBe('sub-1');
      expect(kind<ToolStarted>(subEvents[0], 'toolStarted').toolCallId).toBe('t2');

      const snap = mapper.snapshot('snap-1');
      expect(snap.requestId).toBe('snap-1');
      expect(snap.agents.map((a) => a.agentId)).toEqual([MAIN, 'sub-1']);
      const main = snap.agents[0];
      expect(main.state).toBe(AgentState.WORKING);
      expect(main.lastSeq).toBe(5n);
      expect(main.sessionId).toBe('snap-session');
      expect(main.toolsInFlight).toHaveLength(1);
      expect(main.toolsInFlight[0].toolCallId).toBe('t1');
      expect(main.toolsInFlight[0].name).toBe('Agent');
      expect(main.toolsInFlight[0].status).toBe(ToolStatus.RUNNING);
      const sub = snap.agents[1];
      expect(sub.parentAgentId).toBe(MAIN);
      expect(sub.parentToolCallId).toBe('t1');
      expect(sub.name).toBe('worker');
      expect(sub.background).toBe(false);
      expect(sub.state).toBe(AgentState.WORKING);
      expect(sub.lastSeq).toBe(3n);
      expect(sub.toolsInFlight).toHaveLength(1);
      expect(sub.toolsInFlight[0].toolCallId).toBe('t2');
      expect(sub.toolsInFlight[0].name).toBe('Bash');
      expect(sub.toolsInFlight[0].status).toBe(ToolStatus.RUNNING);

      // Finishing the tool clears the in-flight set.
      const finished = mapper.message(toolResult('t2'));
      expect(finished[0].agentId).toBe('sub-1');
      const after = mapper.snapshot('snap-2');
      expect(after.agents.find((a) => a.agentId === 'sub-1')?.toolsInFlight).toHaveLength(0);
      expect(after.agents.find((a) => a.agentId === 'sub-1')?.lastSeq).toBe(4n);
    });

    it('stamps events with the injected clock', () => {
      const mapper = makeMapper({ now: () => new Date(1_700_000_000_123) });
      const [e] = mapper.message(init());
      expect(e.at).toMatchObject({ seconds: 1_700_000_000n, nanos: 123 * 1_000_000 });
    });
  });

  describe('denied', () => {
    it('applies a denial that arrives before the tool_use, once', () => {
      const mapper = makeMapper();
      mapper.message(init());
      expect(mapper.denied('t9', 'no')).toEqual([]);
      const events = mapper.message({
        type: 'assistant',
        parent_tool_use_id: null,
        message: { content: [{ type: 'tool_use', id: 't9', name: 'Bash', input: {} }] },
      });
      const kinds = events.map((e) => e.kind.case);
      expect(kinds.slice(-2)).toEqual(['toolStarted', 'toolFinished']);
      expect(kind<ToolFinished>(events.at(-1)!, 'toolFinished').status).toBe(ToolStatus.DENIED);
      expect(kind<ToolFinished>(events.at(-1)!, 'toolFinished').error).toBe('no');
      expect(
        mapper.message({ type: 'user', message: { content: [{ type: 'tool_result', tool_use_id: 't9', is_error: true }] } }),
      ).toEqual([]);
      expect(mapper.denied('t9', 'no')).toEqual([]);
    });
  });

  describe('finishAll', () => {
    it('finishes every unended agent with AgentFinished{STOPPED}', () => {
      const mapper = makeMapper();
      const before = mapper.message(taskStarted('sub-1', 't1', 'worker'));
      expect(before.map((e) => e.kind.case)).toEqual(['agentStarted', 'agentStarted', 'stateChanged']);
      const events = mapper.finishAll();
      expect(events.map((e) => [e.agentId, e.kind.case])).toEqual([
        [MAIN, 'agentFinished'],
        ['sub-1', 'agentFinished'],
      ]);
      // seq is per agent: main's second event, sub-1's third.
      expect(events.map((e) => e.seq)).toEqual([2n, 3n]);
      for (const e of events) {
        expect(kind<AgentFinished>(e, 'agentFinished').state).toBe(AgentState.STOPPED);
        expect(kind<AgentFinished>(e, 'agentFinished').error).toBe('');
      }
      // A second call yields nothing.
      expect(mapper.finishAll()).toEqual([]);
      // The snapshot agrees: both agents are STOPPED.
      const agents = Object.fromEntries(mapper.snapshot('req').agents.map((a) => [a.agentId, a.state]));
      expect(agents).toEqual({ [MAIN]: AgentState.STOPPED, 'sub-1': AgentState.STOPPED });
    });

    it('announces main at seq 1 when finished before any SDK activity', () => {
      const mapper = makeMapper();
      const [started, finished] = mapper.finishAll();
      expect(started?.seq).toBe(1n);
      expect(kind<AgentStarted>(started!, 'agentStarted').name).toBe(MAIN);
      expect(finished?.seq).toBe(2n);
      expect(kind<AgentFinished>(finished!, 'agentFinished').state).toBe(AgentState.STOPPED);
    });

    it('leaves already-finished agents alone', () => {
      const mapper = makeMapper();
      mapper.message(init());
      mapper.message(taskStarted('sub-1', 't1', 'worker'));
      mapper.message({ type: 'system', subtype: 'task_notification', task_id: 'sub-1', status: 'failed', summary: 'boom' });
      const events = mapper.finishAll();
      expect(events).toHaveLength(1);
      expect(events[0].agentId).toBe(MAIN);
      expect(kind<AgentFinished>(events[0], 'agentFinished').state).toBe(AgentState.STOPPED);
    });
  });

  describe('provider errors (IMM-2103)', () => {
    // The SDK 0.3.322 shapes: SDKAPIRetryMessage, and the synthetic
    // SDKAssistantMessage with error set that it ends a failed call with.
    const apiRetry = (over: Record<string, unknown> = {}) => ({
      type: 'system',
      subtype: 'api_retry',
      attempt: 2,
      max_retries: 10,
      retry_delay_ms: 1200,
      error_status: 500,
      error: 'server_error',
      session_id: 's',
      ...over,
    });
    const apiError = (text: string, error = 'server_error', parentToolUseId: string | null = null) => ({
      type: 'assistant',
      parent_tool_use_id: parentToolUseId,
      error,
      message: { content: [{ type: 'text', text }] },
    });
    const resultError = (result: string) => ({ type: 'result', subtype: 'success', is_error: true, result });

    it('maps a stream of retries and the final error, the error under the prompt\'s turn', () => {
      const mapper = makeMapper();
      const uuid = mapper.promptSent('p1');
      // A retry carries no stamp, so it starts no turn (IMM-2196); the
      // synthetic error message is the turn's first assistant message, which
      // the CLI stamps, and the error result echoes the uuid.
      const events = [
        ...mapper.message(init()),
        ...mapper.message(apiRetry({ attempt: 1, retry_delay_ms: 500 })),
        ...mapper.message(apiRetry({ attempt: 2, error_status: null, error: 'unknown', retry_delay_ms: 1000 })),
        ...mapper.message(stamped(apiError('API Error: 503 {"type":"error","error":{"message":"loading model"}}'), uuid)),
        ...mapper.message({ ...resultError('API Error: 503 loading model'), user_message_uuid: uuid }),
      ];
      expect(events.map((e) => [e.agentId, Number(e.seq), e.kind.case])).toEqual([
        [MAIN, 1, 'agentStarted'],
        [MAIN, 2, 'providerError'],
        [MAIN, 3, 'providerError'],
        [MAIN, 4, 'promptConsumed'],
        [MAIN, 5, 'turnStarted'],
        [MAIN, 6, 'stateChanged'],
        [MAIN, 7, 'providerError'],
        [MAIN, 8, 'turnCompleted'],
        [MAIN, 9, 'stateChanged'],
      ]);
      expect(kind<TurnStarted>(events[4], 'turnStarted').promptId).toBe('p1');
      const first = kind<ProviderError>(events[1], 'providerError');
      expect({ ...first, $typeName: undefined }).toEqual({
        $typeName: undefined,
        statusCode: 500,
        kind: 'server_error',
        message: 'server_error, HTTP 500; retry 1 of 10 in 500 ms',
        retrying: true,
        attempt: 1,
        maxRetries: 10,
        retryDelayMs: 500,
      });
      const second = kind<ProviderError>(events[2], 'providerError');
      expect(second.statusCode).toBe(0);
      expect(second.kind).toBe('unknown');
      expect(second.message).toBe('unknown, no HTTP response; retry 2 of 10 in 1000 ms');
      const last = kind<ProviderError>(events[6], 'providerError');
      expect(last.statusCode).toBe(503);
      expect(last.kind).toBe('server_error');
      expect(last.retrying).toBe(false);
      expect(last.attempt).toBe(0);
      expect(last.message).toBe('API Error: 503 {"type":"error","error":{"message":"loading model"}}');
      const done = kind<TurnCompleted>(events[7], 'turnCompleted');
      expect(done.success).toBe(false);
      expect(done.promptId).toBe('p1');
    });

    it('names a retry with no response by how long it waited', () => {
      const mapper = primed(makeMapper());
      const events = mapper.message(apiRetry({ error_status: null, no_response: { waited_ms: 30000, retry_wait_ms: 60000 } }));
      const e = kind<ProviderError>(events.at(-1)!, 'providerError');
      expect(e.statusCode).toBe(0);
      expect(e.message).toBe('server_error, no response in 30000 ms; retry 2 of 10 in 1200 ms');
    });

    it('keeps only a real HTTP status', () => {
      const mapper = primed(makeMapper());
      const bad = mapper.message(apiRetry({ error_status: 999 }));
      expect(kind<ProviderError>(bad.at(-1)!, 'providerError').statusCode).toBe(0);
      const text = mapper.message(apiError('API Error: Request timed out.', 'unknown'));
      expect(kind<ProviderError>(text.at(-1)!, 'providerError').statusCode).toBe(0);
    });

    // IMM-2719: the harness keeps the SDK's kind and text verbatim (the
    // contract); the UI classifies a capability error from the text. A retry
    // notice has no body, so only the final error can be classified, and the
    // SDK's own retry of a 500 is visible here as retrying notices that
    // precede it (Huddle adds no retry of its own).
    it('passes a capability error through verbatim as server_error, its retries bodyless', () => {
      const text =
        'API Error: 500 image input is not supported - hint: if this is unexpected, you may need to provide the mmproj. This is a server-side issue, usually temporary - try again in a moment.';
      const mapper = primed(makeMapper());
      const retry = kind<ProviderError>(mapper.message(apiRetry({ attempt: 1 })).at(-1)!, 'providerError');
      expect(retry.retrying).toBe(true);
      expect(retry.message).not.toMatch(/image input/);
      const last = kind<ProviderError>(mapper.message(apiError(text)).at(-1)!, 'providerError');
      expect(last.kind).toBe('server_error');
      expect(last.statusCode).toBe(500);
      expect(last.message).toBe(text);
    });

    it('does not report the error text as a message', () => {
      const mapper = primed(makeMapper());
      const events = mapper.message(apiError('API Error: 500 boom'));
      expect(events.map((e) => e.kind.case)).toEqual(['turnStarted', 'stateChanged', 'providerError']);
    });

    it('an assistant message without error is a message, not a provider error', () => {
      const mapper = primed(makeMapper());
      const events = mapper.message(assistantText('API Error: 500 is what the user asked about'));
      expect(events.map((e) => e.kind.case)).toEqual(['turnStarted', 'stateChanged', 'message']);
    });

    it('redacts secrets and cuts the message to 500 characters', () => {
      const mapper = primed(makeMapper({ secrets: ['sk-live-abc123'] }));
      const long = 'API Error: 401 bad key sk-live-abc123\n\n  ' + 'x'.repeat(600);
      const e = kind<ProviderError>(mapper.message(apiError(long, 'authentication_failed')).at(-1)!, 'providerError');
      expect(e.message).not.toContain('sk-live-abc123');
      expect(e.message.startsWith('API Error: 401 bad key [redacted] xxx')).toBe(true);
      expect(e.message.length).toBe(500);
      expect(e.message.endsWith('...')).toBe(true);
      expect(e.statusCode).toBe(401);
    });

    it('attributes a sub-agent\'s provider error to the sub-agent', () => {
      const mapper = primed(makeMapper());
      mapper.message(assistantToolUse('call_agent', 'Agent'));
      mapper.message(taskStarted('sub1', 'call_agent'));
      const retry = mapper.message(apiRetry({ parent_tool_use_id: 'call_agent' }));
      expect(retry.map((e) => [e.agentId, e.kind.case])).toEqual([['sub1', 'providerError']]);
      const failed = mapper.message(apiError('API Error: 500 x', 'server_error', 'call_agent'));
      expect(failed.map((e) => [e.agentId, e.kind.case])).toEqual([['sub1', 'providerError']]);
    });
  });
});
describe('thinking blocks (IMM-2013)', () => {
  // The shape of an assistant message as the SDK streams it, here with a
  // thinking block before the answer (see claude-stream-single.jsonl).
  const withThinking = (content: unknown[], extra: Record<string, unknown> = {}) => ({
    type: 'assistant',
    parent_tool_use_id: null,
    message: { content },
    ...extra,
  });

  it('maps a thinking block to Thought, apart from and before the answer', () => {
    const mapper = primed(makeMapper());
    const events = mapper.message(
      withThinking([
        { type: 'thinking', thinking: 'The user wants a count.', signature: 'sig' },
        { type: 'text', text: 'There are 4 files.' },
      ]),
    );
    const kinds = events.map((e) => e.kind.case).filter((c) => c === 'thought' || c === 'message');
    expect(kinds).toEqual(['thought', 'message']);
    const t = events.find((e) => e.kind.case === 'thought')!;
    expect(t.agentId).toBe(MAIN);
    expect(kind<{ text: string }>(t, 'thought').text).toBe('The user wants a count.');
    const m = events.find((e) => e.kind.case === 'message')!;
    expect(kind<{ text: string }>(m, 'message').text).toBe('There are 4 files.');
    expect(m.seq).toBe(t.seq + 1n);
  });

  it('sends no Thought for redacted_thinking or an empty thinking block', () => {
    const mapper = primed(makeMapper());
    const events = mapper.message(
      withThinking([
        { type: 'redacted_thinking', data: 'opaque' },
        { type: 'thinking', thinking: '', signature: '' },
      ]),
    );
    expect(events.filter((e) => e.kind.case === 'thought')).toEqual([]);
  });

  it('sends no Thought from the synthetic error message of a failed provider call', () => {
    const mapper = primed(makeMapper());
    const events = mapper.message(
      withThinking([{ type: 'thinking', thinking: 'half a thought' }, { type: 'text', text: 'API Error: 500' }], {
        error: 'server_error',
      }),
    );
    expect(events.map((e) => e.kind.case)).not.toContain('thought');
    expect(events.map((e) => e.kind.case)).toContain('providerError');
  });
});

describe('permission requests (IMM-2063)', () => {
  it('reports the real target and cwd of a file edit, from the cwd it last reported (IMM-2579)', () => {
    const mapper = makeMapper();
    mapper.message({ type: 'system', subtype: 'init', session_id: 's', cwd: '/tmp' });
    const [, ev] = mapper.permissionRequested({
      requestId: 'e1', toolName: 'Write', toolInput: { file_path: '/tmp/a-new-file.txt' }, toolUseId: 't9', suggestions: [],
    });
    if (ev.kind.case !== 'permissionRequested') throw new Error(ev.kind.case);
    expect(ev.kind.value.targetRealPath).toMatch(/a-new-file\.txt$/);
    expect(ev.kind.value.cwdRealPath).not.toBe('');
    const bash = mapper.permissionRequested({ requestId: 'e2', toolName: 'Bash', toolInput: { command: 'ls' }, toolUseId: 't8', suggestions: [] });
    const bk = bash[bash.length - 1];
    if (bk.kind.case !== 'permissionRequested') throw new Error(bk.kind.case);
    expect(bk.kind.value.targetRealPath).toBe('');
    expect(bk.kind.value.cwdRealPath).toBe('');
  });

  it('reports a usable clone as the cwd for an edit inside it (IMM-3051)', () => {
    const mapper = makeMapper();
    mapper.message({ type: 'system', subtype: 'init', session_id: 's', cwd: '/tmp' });
    mapper.setEditRoots(['/usr']);
    const [, ev] = mapper.permissionRequested({ requestId: 'e1', toolName: 'Edit', toolInput: { file_path: '/usr/x/new.txt' }, toolUseId: 't9', suggestions: [] });
    if (ev.kind.case !== 'permissionRequested') throw new Error(ev.kind.case);
    expect(ev.kind.value.cwdRealPath).toMatch(/\/usr$/);
  });

  const ask = (over: Partial<Parameters<Mapper['permissionRequested']>[0]> = {}) => ({
    requestId: 'r1',
    toolName: 'Bash',
    toolInput: { command: 'ls' } as Record<string, unknown>,
    toolUseId: 't1',
    suggestions: [],
    ...over,
  });

  it('sends the whole input, redacted, and flags it only when cut', () => {
    const mapper = makeMapper({ secrets: ['topsecret'] });
    const long = 'x'.repeat(600);
    const [, ev] = mapper.permissionRequested(ask({ toolInput: { command: `echo topsecret ${long}` } }));
    if (ev.kind.case !== 'permissionRequested') throw new Error(ev.kind.case);
    expect(ev.kind.value.inputJson).toBe(JSON.stringify({ command: `echo [redacted] ${long}` }));
    expect(ev.kind.value.inputTruncated).toBe(false);

    const [big] = mapper.permissionRequested(ask({ requestId: 'r2', toolInput: { content: 'y'.repeat(MAX_PAYLOAD_BYTES + 10) } }));
    if (big.kind.case !== 'permissionRequested') throw new Error(big.kind.case);
    expect(Buffer.byteLength(big.kind.value.inputJson, 'utf8')).toBeLessThanOrEqual(MAX_PAYLOAD_BYTES);
    expect(big.kind.value.inputTruncated).toBe(true);
  });

  it('ignores a resolution for a request it never held', () => {
    expect(makeMapper().permissionResolved('nope', 1)).toEqual([]);
  });
});

describe('contextUsage (IMM-2455)', () => {
  const fill = (m: Mapper, r: unknown) =>
    m.contextUsage(r).filter((e) => e.kind.case === 'contextUsage').map((e) => (e.kind.case === 'contextUsage' ? e.kind.value : undefined));

  it('maps getContextUsage to used against the raw window, estimated, on main', () => {
    const m = makeMapper();
    const events = m.contextUsage({ totalTokens: 41_000.4, rawMaxTokens: 200_000, maxTokens: 167_000, model: 'claude-x' });
    expect(events.map((e) => [e.agentId, e.kind.case])).toEqual([
      ['main', 'agentStarted'],
      ['main', 'contextUsage'],
    ]);
    expect(fill(m, { totalTokens: 41_000.4, rawMaxTokens: 200_000, maxTokens: 167_000, model: 'claude-x' })).toEqual([
      expect.objectContaining({ usedTokens: 41_000n, windowTokens: 200_000n, estimated: true, model: 'claude-x' }),
    ]);
  });

  it('falls back to maxTokens, then 0, for the window', () => {
    const m = makeMapper();
    expect(fill(m, { totalTokens: 10, maxTokens: 100 })[0]).toMatchObject({ windowTokens: 100n });
    expect(fill(m, { totalTokens: 10, rawMaxTokens: 0, maxTokens: 0 })[0]).toMatchObject({ windowTokens: 0n, model: '' });
  });

  it('sends nothing for an answer without a usable count', () => {
    const m = makeMapper();
    for (const r of [undefined, null, 'x', {}, { totalTokens: -1 }, { totalTokens: Number.NaN }, { totalTokens: '5' }]) {
      expect(fill(m, r), JSON.stringify(r)).toEqual([]);
    }
  });

  it('carries the request id only on main and only while a CompactContext runs', () => {
    const m = makeMapper();
    const id = (evs: ReturnType<Mapper['hook']>) => evs.flatMap((e) => (e.kind.case === 'compaction' ? [e.kind.value.requestId] : []));
    expect(id(m.hook({ hook_event_name: 'PreCompact', trigger: 'auto' }))).toEqual(['']);
    m.compactRequested('c1');
    expect(id(m.hook({ hook_event_name: 'PreCompact', trigger: 'manual' }))).toEqual(['c1']);
    expect(id(m.hook({ hook_event_name: 'PostCompact', trigger: 'manual' }))).toEqual(['c1']);
    // FINISHED was sent: a later one is no longer ours.
    expect(id(m.hook({ hook_event_name: 'PostCompact', trigger: 'manual' }))).toEqual(['']);
    expect(m.compactPending()).toBe(true);
    expect(m.compactSettled().map((e) => e.kind.case)).toEqual(['stateChanged']);
    expect(m.compactPending()).toBe(false);
    expect(m.compactSettled()).toEqual([]);
  });

  it('drops the late PreCompact and PostCompact of a request already settled as failed, and nothing else', () => {
    const m = primed(makeMapper());
    m.compactRequested('c1');
    const settled = m.compactSettled('timed out');
    expect(settled.filter((e) => e.kind.case === 'compaction').map((e) => kind<Compaction>(e, 'compaction').requestId)).toEqual(['c1']);
    const activity = () => m.snapshot('r').agents.find((a) => a.agentId === 'main')!.activity;
    const before = activity();
    expect(m.hook({ hook_event_name: 'PreCompact', trigger: 'manual' }).filter((e) => e.kind.case === 'compaction')).toEqual([]);
    expect(activity()).toBe(before);
    expect(m.hook({ hook_event_name: 'PostCompact', trigger: 'manual' }).filter((e) => e.kind.case === 'compaction')).toEqual([]);
    // Only that one: a later manual or auto compaction is reported again.
    expect(m.hook({ hook_event_name: 'PostCompact', trigger: 'manual' }).filter((e) => e.kind.case === 'compaction')).toHaveLength(1);
    m.compactRequested('c2');
    m.compactSettled('timed out');
    expect(m.hook({ hook_event_name: 'PreCompact', trigger: 'auto' }).filter((e) => e.kind.case === 'compaction')).toHaveLength(1);
    // A request whose FINISHED went out normally leaves nothing to drop.
    const n = primed(makeMapper());
    n.compactRequested('c3');
    n.hook({ hook_event_name: 'PostCompact', trigger: 'manual' });
    n.compactSettled();
    expect(n.hook({ hook_event_name: 'PostCompact', trigger: 'manual' }).filter((e) => e.kind.case === 'compaction')).toHaveLength(1);
    // A new request starts clean: once it is answered, nothing of the old one is dropped.
    const o = primed(makeMapper());
    o.message(assistantToolUse('call_a', 'Agent'));
    o.message(taskStarted('sub-1', 'call_a'));
    o.compactRequested('c4');
    o.compactSettled('timed out');
    // A sub-agent's manual compaction is not main's late one.
    expect(o.hook({ hook_event_name: 'PostCompact', trigger: 'manual', agent_id: 'sub-1' }).filter((e) => e.kind.case === 'compaction')).toHaveLength(1);
    o.compactRequested('c5');
    o.hook({ hook_event_name: 'PostCompact', trigger: 'manual' });
    o.compactSettled();
    expect(o.hook({ hook_event_name: 'PostCompact', trigger: 'manual' }).filter((e) => e.kind.case === 'compaction')).toHaveLength(1);
  });

  it("does not take a sub-agent's compaction for the one Huddle asked for", () => {
    const m = primed(makeMapper());
    m.message(assistantToolUse('call_a', 'Agent'));
    m.message(taskStarted('sub-1', 'call_a'));
    m.compactRequested('c1');
    const evs = m.hook({ hook_event_name: 'PostCompact', trigger: 'manual', agent_id: 'sub-1' });
    const c = evs.find((e) => e.kind.case === 'compaction')!;
    expect(c.agentId).toBe('sub-1');
    expect(kind<Compaction>(c, 'compaction').requestId).toBe('');
    // Main's FINISHED is still owed.
    expect(m.compactSettled().filter((e) => e.kind.case === 'compaction')).toHaveLength(1);
  });
});

describe('garbage-collecting finished sub-agents (IMM-2584)', () => {
  const TTL = FINISHED_AGENT_TTL_MS;
  afterEach(() => vi.useRealTimers());
  const live = () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date(1_700_000_000_000));
    const mapper = makeMapper({ now: () => new Date() });
    mapper.message(init());
    return mapper;
  };
  const ids = (m: Mapper) => m.snapshot('r').agents.map((a) => a.agentId);
  const note = (task_id: string, status = 'completed') => ({ type: 'system', subtype: 'task_notification', task_id, status, summary: 'x' });
  const spawn = (m: Mapper, id: string, parentCall = id + '-call') => {
    m.message(assistantToolUse(parentCall, 'Agent'));
    m.message({ ...taskStarted(id, parentCall, 'worker'), task_type: 'local_agent' });
  };

  it('drops a STOPPED and a FAILED sub-agent only after the window, never main', () => {
    const m = live();
    spawn(m, 'a');
    spawn(m, 'b');
    m.message(note('a'));
    m.message(note('b', 'failed'));
    vi.advanceTimersByTime(TTL - 1);
    expect(ids(m)).toEqual(['main', 'a', 'b']);
    vi.advanceTimersByTime(1);
    expect(ids(m)).toEqual(['main']);
    vi.advanceTimersByTime(10 * TTL);
    expect(ids(m)).toEqual(['main']);
  });

  it('never drops main, even once finishAll has stopped it', () => {
    const m = live();
    spawn(m, 'a');
    m.message(toolResult('a-call'));
    m.finishAll();
    vi.advanceTimersByTime(2 * TTL);
    expect(ids(m)).toEqual(['main']);
    expect(m.snapshot('r').agents[0]!.state).toBe(AgentState.STOPPED);
  });

  it('keeps a running sub-agent however long it runs', () => {
    const m = live();
    spawn(m, 'a');
    vi.advanceTimersByTime(5 * TTL);
    expect(ids(m)).toEqual(['main', 'a']);
  });

  it('keeps a finished parent while a child is still in the map, then removes both', () => {
    const m = live();
    spawn(m, 'p');
    m.message({ type: 'assistant', parent_tool_use_id: 'p-call', message: { content: [{ type: 'tool_use', id: 'c-call', name: 'Agent', input: {} }] } });
    m.message({ ...taskStarted('c', 'c-call', 'worker'), task_type: 'local_agent' });
    m.message(toolResult('c-call'));
    m.message(note('p'));
    vi.advanceTimersByTime(TTL + 1);
    expect(ids(m)).toEqual(['main', 'p', 'c']); // c is still running
    m.message(note('c'));
    vi.advanceTimersByTime(TTL - 1);
    expect(ids(m)).toEqual(['main', 'p', 'c']);
    vi.advanceTimersByTime(1);
    expect(ids(m)).toEqual(['main']);
  });

  it('keeps a finished sub-agent that holds a permission request until it clears', () => {
    const m = live();
    spawn(m, 'a');
    m.message({ type: 'assistant', parent_tool_use_id: 'a-call', message: { content: [{ type: 'tool_use', id: 'x1', name: 'Bash', input: {} }] } });
    m.permissionRequested({ requestId: 'rq', toolName: 'Bash', toolInput: {}, toolUseId: 'x1', sdkAgentId: 'a', suggestions: [] });
    m.message(toolResult('x1'));
    m.message(note('a'));
    vi.advanceTimersByTime(2 * TTL);
    expect(ids(m)).toEqual(['main', 'a']);
  });

  it('keeps a finished sub-agent with a tool still in flight', () => {
    const m = live();
    spawn(m, 'a');
    m.message({ type: 'assistant', parent_tool_use_id: 'a-call', message: { content: [{ type: 'tool_use', id: 'x1', name: 'Bash', input: {} }] } });
    m.message(note('a'));
    vi.advanceTimersByTime(2 * TTL);
    expect(ids(m)).toEqual(['main', 'a']);
  });

  it('counts the window from the finish, and a late notification does not extend it', () => {
    const m = live();
    spawn(m, 'a');
    vi.advanceTimersByTime(3 * TTL);
    m.message(note('a'));
    vi.advanceTimersByTime(TTL / 2);
    m.message(note('a'));
    vi.advanceTimersByTime(TTL / 2);
    expect(ids(m)).toEqual(['main']);
  });

  it('stays bounded over a long session of many sub-agents, and the stream is untouched', () => {
    const m = live();
    let started = 0;
    let finished = 0;
    for (let i = 0; i < 2000; i++) {
      const id = `s${i}`;
      started += m.message(assistantToolUse(`${id}-call`, 'Agent')).length >= 0 ? 1 : 0;
      for (const e of m.message({ ...taskStarted(id, `${id}-call`, 'worker'), task_type: 'local_agent' })) if (e.kind.case === 'agentStarted') started++;
      for (const e of m.message(note(id))) if (e.kind.case === 'agentFinished') finished++;
      m.message(toolResult(`${id}-call`));
      vi.advanceTimersByTime(30_000);
      // At most the window's worth of agents, whatever the session's length.
      expect(ids(m).length).toBeLessThanOrEqual(1 + Math.ceil(TTL / 30_000) + 1);
    }
    expect(finished).toBe(2000);
    expect(started).toBeGreaterThanOrEqual(2000);
    // The map's own bookkeeping is bounded too.
    const inner = m as unknown as { tools: Map<string, unknown>; nextSeq: Map<string, number>; spawnedBy: Map<string, string> };
    expect(inner.tools.size).toBeLessThan(50);
    expect(inner.nextSeq.size).toBeLessThan(50);
    expect(inner.spawnedBy.size).toBeLessThan(50);
  });
});

describe('multi-line secret redaction (IMM-2611)', () => {
  const BODY = [
    'MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj',
    'MMrXDcYNJLbzHgRMhWfNvtJ6DvZhZbSGsX0ZRtvgeD4cHQpGMBYV3S9/9D3cYdEF',
    'Hb7pCGdl3YbqTr8oPRjOQ6V5RlRBfLq0x0d0p3s8W3H6v9GzN2xwWzPO3oVF1LLG',
  ];
  const PEM = ['-----BEGIN PRIVATE KEY-----', ...BODY, '-----END PRIVATE KEY-----'].join('\n') + '\n';

  it('redacts a 3-line excerpt of a multi-line secret in hook payloads', () => {
    const mapper = makeMapper({ secrets: redactionValues([PEM]) });
    const excerpt = BODY.join('\n');
    const [e] = primed(mapper).hook({ hook_event_name: 'PostToolUse', output: excerpt });
    const h = kind<Hook>(e, 'hook');
    for (const line of BODY) expect(h.payloadJson).not.toContain(line);
    expect(h.payloadJson).toContain('"output":"[redacted]\\n[redacted]\\n[redacted]"');
  });

  it('still redacts the whole value when it appears intact', () => {
    const mapper = makeMapper({ secrets: redactionValues([PEM]) });
    const [e] = primed(mapper).hook({ hook_event_name: 'PostToolUse', output: PEM });
    expect(kind<Hook>(e, 'hook').payloadJson).not.toContain(BODY[0]);
  });

  it('leaves text alone when only a single-line secret is configured', () => {
    const mapper = makeMapper({ secrets: redactionValues(['sk-live-abc123def456']) });
    const [e] = primed(mapper).hook({ hook_event_name: 'PostToolUse', data: BODY[0] });
    expect(kind<Hook>(e, 'hook').payloadJson).toContain(BODY[0]);
  });
});

// IMM-2624: each agent's model is its own, never the conversation's by guess.
describe('agent models (IMM-2624)', () => {
  const OPUS = 'claude-opus-5-5';
  const SONNET = 'claude-sonnet-5-5';
  const HAIKU = 'claude-haiku-4-5';
  const asst = (model: string | undefined, parent: string | null, text = 'hi') => ({
    type: 'assistant',
    parent_tool_use_id: parent,
    message: { model, content: [{ type: 'text', text }] },
  });

  /** The model each agent is announced with, then as corrected, in event order. */
  function models(events: AgentEvent[]): { agent: string; case: string; model: string }[] {
    const out: { agent: string; case: string; model: string }[] = [];
    for (const e of events) {
      if (e.kind.case === 'agentStarted' || e.kind.case === 'agentModelChanged') {
        out.push({ agent: e.agentId, case: e.kind.case, model: (e.kind.value as { model: string }).model });
      }
    }
    return out;
  }

  function spawn(mapper: Mapper, call: string, task: string, input: Record<string, unknown>): AgentEvent[] {
    return [...mapper.message(assistantToolUse(call, 'Agent', input)), ...mapper.message(taskStarted(task, call))];
  }

  it('gives an Opus main and Sonnet and Haiku sub-agents three models, from the tool input then from message.model', () => {
    const mapper = makeMapper({ model: OPUS });
    const events = [...mapper.message(init())];
    events.push(...spawn(mapper, 'call-s', 'sub-s', { model: 'sonnet' }));
    events.push(...spawn(mapper, 'call-h', 'sub-h', { model: 'haiku' }));
    // Before any sub-agent message: the requested aliases, main on the conversation model.
    expect(models(events)).toEqual([
      { agent: MAIN, case: 'agentStarted', model: OPUS },
      { agent: 'sub-s', case: 'agentStarted', model: 'sonnet' },
      { agent: 'sub-h', case: 'agentStarted', model: 'haiku' },
    ]);
    const later = [
      ...mapper.message(asst(OPUS, null)),
      ...mapper.message(asst(SONNET, 'call-s')),
      ...mapper.message(asst(HAIKU, 'call-h')),
      ...mapper.message(asst(HAIKU, 'call-h', 'again')),
    ];
    // After: the real names, once each; main already ran on OPUS so says nothing.
    expect(models(later)).toEqual([
      { agent: 'sub-s', case: 'agentModelChanged', model: SONNET },
      { agent: 'sub-h', case: 'agentModelChanged', model: HAIKU },
    ]);
    const snap = mapper.snapshot('r1');
    expect(Object.fromEntries(snap.agents.map((a) => [a.agentId, a.model]))).toEqual({ main: OPUS, 'sub-s': SONNET, 'sub-h': HAIKU });
  });

  it('resolves inherit to the spawning agent model', () => {
    const mapper = makeMapper({ model: OPUS });
    mapper.message(init());
    const ev = spawn(mapper, 'call-i', 'sub-i', { model: 'inherit' });
    expect(models(ev)).toEqual([{ agent: 'sub-i', case: 'agentStarted', model: OPUS }]);
    // A sub-agent that is itself unknown passes its unknown on, never main's model.
    spawn(mapper, 'call-u', 'sub-u', {});
    const nested = [...mapper.message(assistantToolUse('call-n', 'Agent', { model: 'inherit' })), ...mapper.message(taskStarted('sub-n', 'call-n'))];
    expect(models(nested)).toEqual([{ agent: 'sub-n', case: 'agentStarted', model: OPUS }]);
  });

  it('leaves an unknown model empty, never the parent model', () => {
    const mapper = makeMapper({ model: OPUS });
    mapper.message(init());
    const ev = spawn(mapper, 'call-x', 'sub-x', { description: 'no model given' });
    expect(models(ev)).toEqual([{ agent: 'sub-x', case: 'agentStarted', model: '' }]);
    // A message that names no model, and the SDK's synthetic error message, leave it unknown.
    const none = [...mapper.message(asst(undefined, 'call-x')), ...mapper.message({ ...asst('<synthetic>', 'call-x'), error: 'x' })];
    expect(models(none)).toEqual([]);
    expect(mapper.snapshot('r').agents.find((a) => a.agentId === 'sub-x')?.model).toBe('');
    // Each synthetic marker alone is enough: an error message that names a real model, and '<synthetic>' with no error.
    expect(models(mapper.message({ ...asst(SONNET, 'call-x'), error: 'rate_limit' }))).toEqual([]);
    expect(models(mapper.message(asst('<synthetic>', 'call-x')))).toEqual([]);
    // The first real message still counts after those.
    expect(models(mapper.message(asst(SONNET, 'call-x')))).toEqual([{ agent: 'sub-x', case: 'agentModelChanged', model: SONNET }]);
  });

  it('reads the requested model only from an Agent or Task call', () => {
    const mapper = makeMapper({ model: OPUS });
    mapper.message(init());
    mapper.message(assistantToolUse('call-bash', 'Bash', { model: 'haiku' }));
    expect(models(mapper.message(taskStarted('sub-b', 'call-bash')))).toEqual([{ agent: 'sub-b', case: 'agentStarted', model: '' }]);
    mapper.message(assistantToolUse('call-task', 'Task', { model: 'opus' }));
    expect(models(mapper.message(taskStarted('sub-t', 'call-task')))).toEqual([{ agent: 'sub-t', case: 'agentStarted', model: 'opus' }]);
  });

  it('corrects main from its own first message when the provider maps it elsewhere', () => {
    const mapper = makeMapper({ model: OPUS });
    mapper.message(init());
    const ev = mapper.message(asst('gpt-oss:20b', null));
    expect(models(ev)).toEqual([{ agent: MAIN, case: 'agentModelChanged', model: 'gpt-oss:20b' }]);
    expect(models(mapper.message(asst('other', null)))).toEqual([]);
  });

  it('does not take a message of an unknown parent call as main\'s', () => {
    const mapper = makeMapper({ model: OPUS });
    mapper.message(init());
    expect(models(mapper.message(asst(SONNET, 'call-unknown')))).toEqual([]);
  });
});

describe('model-call activity (IMM-2636)', () => {
  const startOf = (parent: string | null = null) => ({
    type: 'stream_event',
    parent_tool_use_id: parent,
    event: { type: 'message_start', message: { role: 'assistant', content: [] } },
  });
  const delta = (parent: string | null = null) => ({
    type: 'stream_event',
    parent_tool_use_id: parent,
    event: { type: 'content_block_delta', index: 0, delta: { type: 'text_delta', text: 'x' } },
  });

  /** Each StateChanged as agent:STATE/ACTIVITY, in event order. */
  function states(events: AgentEvent[]): string[] {
    return events
      .filter((e) => e.kind.case === 'stateChanged')
      .map((e) => {
        const v = e.kind.value as { state: AgentState; activity: Activity };
        return `${e.agentId}:${AgentState[v.state]}/${Activity[v.activity]}`;
      });
  }

  /** A mapper whose main has an open turn (WORKING, no activity yet). */
  function working(): Mapper {
    const mapper = makeMapper();
    mapper.message(init());
    mapper.message(assistantText('go'));
    return mapper;
  }

  it('moves main model call, tool, model call, idle across one turn', () => {
    const mapper = makeMapper();
    mapper.message(init());
    const all: string[] = [];
    all.push(...states(mapper.message(assistantText('first'))));
    all.push(...states(mapper.message(startOf())));
    all.push(...states(mapper.message(assistantToolUse('t1', 'Bash'))));
    all.push(...states(mapper.message(toolResult('t1'))));
    all.push(...states(mapper.message(startOf())));
    all.push(...states(mapper.message(assistantText('done'))));
    all.push(...states(mapper.message({ type: 'result', is_error: false, result: 'ok' })));
    // The turn opens WORKING with no activity; the call sets MODEL_CALL, held through the tool and the next call
    // (the hub shows TOOL while t1 is in flight, then the stored MODEL_CALL again); the result ends it IDLE.
    expect(all).toEqual(['main:WORKING/UNSPECIFIED', 'main:WORKING/MODEL_CALL', 'main:IDLE/UNSPECIFIED']);
  });

  it('sets a sub-agent by the Agent call its message_start names', () => {
    const mapper = working();
    mapper.message(assistantToolUse('call-a', 'Agent'));
    mapper.message(taskStarted('sub-a', 'call-a'));
    expect(states(mapper.message(startOf('call-a')))).toEqual(['sub-a:WORKING/MODEL_CALL']);
  });

  it('ignores deltas and other stream events', () => {
    expect(states(working().message(delta()))).toEqual([]);
  });

  it('ignores a message_start whose parent call is no known sub-agent', () => {
    expect(states(working().message(startOf('call-unknown')))).toEqual([]);
  });

  it('leaves an agent that is not WORKING alone: idle, awaiting permission, finished', () => {
    const idle = makeMapper();
    idle.message(init());
    expect(states(idle.message(startOf()))).toEqual([]);

    const mapper = working();
    mapper.message(assistantToolUse('call-b', 'Agent'));
    mapper.message(taskStarted('sub-b', 'call-b'));
    mapper.message({ type: 'system', subtype: 'task_notification', task_id: 'sub-b', status: 'completed' });
    expect(states(mapper.message(startOf('call-b')))).toEqual([]);

    const waiting = working();
    waiting.message({ type: 'system', subtype: 'session_state_changed', state: 'requires_action' });
    expect(states(waiting.message(startOf()))).toEqual([]);
  });

  it('does not send MODEL_CALL again for the same activity, nor over COMPACTING', () => {
    const mapper = working();
    expect(states(mapper.message(startOf()))).toEqual(['main:WORKING/MODEL_CALL']);
    expect(states(mapper.message(startOf()))).toEqual([]);

    const compacting = working();
    compacting.hook({ hook_event_name: 'PreCompact', trigger: 'auto' });
    expect(states(compacting.message(startOf()))).toEqual([]);
  });

  it('a permission answer clears the activity, so the next call reports MODEL_CALL again', () => {
    const mapper = working();
    mapper.message(startOf());
    mapper.message({ type: 'system', subtype: 'session_state_changed', state: 'requires_action' });
    expect(states(mapper.message({ type: 'system', subtype: 'session_state_changed', state: 'running' }))).toEqual(['main:WORKING/UNSPECIFIED']);
    expect(states(mapper.message(startOf()))).toEqual(['main:WORKING/MODEL_CALL']);
  });
});
