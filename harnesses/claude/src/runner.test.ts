import { describe, expect, it, vi } from 'vitest';
import type { RepoOutcome } from './repoClone.js';
import type { VolumeMount } from './volumeMounts.js';
import type { SDKMessage, SDKUserMessage } from '@anthropic-ai/claude-agent-sdk';
import { create } from '@bufbuild/protobuf';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import {
  Activity,
  DispatchResultSchema,
  AgentState,
  CompactionPhase,
  CompactionTrigger,
  HookCategory,
  PermissionAnswerer,
  PermissionDecisionSchema,
  PermissionOutcome,
  QuestionAnswerSchema,
  QuestionOutcome,
  ToolStatus,
  TurnFailure,
  type AgentEvent,
  type AgentFinished,
  type AgentStarted,
  type Compaction,
  type ContextUsage,
  type Hook,
  type Message,
  type PermissionRequested,
  type PermissionResolved,
  type ProviderError,
  type QuestionAnswered,
  type QuestionAsked,
  type StateChanged,
  type ToolFinished,
  type ToolStarted,
  type TurnCompleted,
  type TurnStarted,
} from './gen/huddle/harness/v1/harness_pb.js';
import { COMPACT_NOT_DONE_REASON, Mapper, MISSING_STAMP_REASON, NO_REPLAY_REASON, NO_REPLAY_SAID, TURN_INTERRUPTED_REASON } from './mapper.js';
import { countedTurnIds, FakeCli, replay, stamped } from './cliStamp.js';
import {
  ALLOWED_TOOLS,
  TOOL_SEARCH_ENV,
  usesToolSearch,
  usesWebSearch,
  MAX_RETRIES_ENV,
  COMPACT_BOUND_MS,
  COMPACT_BUSY_REASON,
  COMPACT_COMMAND,
  COMPACT_QUERY_ENDED_REASON,
  COMPACT_RUNNING_REASON,
  COMPACT_STOPPED_MID_REASON,
  COMPACT_STOPPED_REASON,
  COMPACT_TIMEOUT_REASON,
  COMPACT_UNATTENDED_REASON,
  MISSING_STAMP_ERROR,
  NO_REPLAY_ERROR,
  REPLAY_USER_MESSAGES_FLAG,
  QUERY_ENDED_REASON,
  BAD_INPUT_REASON,
  CANCEL_REASON,
  decisionFromWire,
  DENY_REASON,
  HOOK_NAMES,
  offerSuggestions,
  PERSON_DENY_REASON,
  answerFromWire,
  answerFor,
  BAD_QUESTION_REASON,
  DISCUSS_ANSWER,
  TIMEOUT_ANSWER,
  readQuestions,
  isToolAllowed,
  type QueryFn,
  type QueryHandle,
  Runner,
  ruleMatchable,
  ruleMatches,
  COMMAND_RUNNERS,
  RULE_RECORDED_MAX,
  SESSION_DENY_REASON,
  bashAllowedByRules,
  SESSION_RULE_DENY_REASON,
  SESSION_STOPPED_REASON,
  SWAP_WAITING_REASON,
  selectAllowedTools,
  attachmentsFromWire,
  filesNote,
  promptContent,
  safeFileName,
  uniqueFileNames,
  writeAttachmentFiles,
  type PromptAttachment,
  type RunnerOptions,
  SDK_SUBAGENT_TOOLS,
} from './runner.js';
import { DISPATCH_TOOL, DispatchBroker, runDispatchTool } from './dispatch.js';
import { GoalEnforcer, GOAL_SERVER, GOAL_TOOL, GOAL_PROPOSE_TOOL, type GoalOutcomeOut } from './goal.js';

const MAIN = 'main';

function makeMapper(): Mapper {
  return new Mapper({ model: 'test-model', provider: 'test-provider', now: () => new Date(1_700_000_000_000), newTurnId: countedTurnIds() });
}

function kind<T>(event: AgentEvent, name: string): T {
  if (event.kind.case !== name) throw new Error(`expected kind ${name}, got ${event.kind.case}`);
  return event.kind.value as unknown as T;
}

const assistantText = (text: string) => ({
  type: 'assistant',
  parent_tool_use_id: null,
  message: { content: [{ type: 'text', text }] },
});
const assistantToolUse = (id: string, name: string) => ({
  type: 'assistant',
  parent_tool_use_id: null,
  message: { content: [{ type: 'tool_use', id, name, input: {} }] },
});
const resultOk = () => ({ type: 'result', is_error: false, result: 'ok' });

// A 1x1 PNG (IMM-2220), as Huddle would send it: the fetched bytes.
const ONE_PNG_BASE64 = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==';
const ONE_PNG: PromptAttachment = { mediaType: 'image/png', data: new Uint8Array(Buffer.from(ONE_PNG_BASE64, 'base64')), name: 'page.png', inline: true };

type HookCallback = (input: unknown, toolUseId: unknown, extra: unknown) => Promise<unknown>;
type HookRecord = Record<string, Array<{ matcher?: string; hooks: HookCallback[] }>>;
type QueryFnParams = Parameters<QueryFn>[0];

// A fake SDK query: the test feeds messages when it wants, and the fake
// records interrupt/close. Mirrors the pull-based behavior of the real Query.
// The fake reads the prompts the runner pushes, as the CLI would, and by
// default stamps the fed frames the way the CLI does (FakeCli, IMM-2196),
// from the uuid each pushed message carries; { cli: false } feeds frames
// exactly as given. calls[i].prompt replays what the runner pushed, so a
// test can read it too. Fed frames are delivered on the next macrotask,
// after the fake has read any prompt pushed before them.
function fakeQuery(opts: { cli?: boolean; fold?: boolean; batch?: boolean } = {}) {
  const queue: SDKMessage[] = [];
  const waiters: Array<(r: IteratorResult<SDKMessage>) => void> = [];
  let closed = false;
  const query: QueryHandle = {
    interrupt: vi.fn(async () => undefined),
    close: vi.fn(() => {
      closed = true;
      for (const w of waiters.splice(0)) w({ value: undefined, done: true });
    }),
    [Symbol.asyncIterator]() {
      return {
        next(): Promise<IteratorResult<SDKMessage>> {
          const value = queue.shift();
          if (value !== undefined) return Promise.resolve({ value, done: false });
          if (closed) return Promise.resolve({ value: undefined, done: true });
          return new Promise((resolve) => waiters.push(resolve));
        },
      };
    },
  };
  const cli = opts.cli === false ? undefined : new FakeCli({ fold: opts.fold, batch: opts.batch });
  const deliver = (m: Record<string, unknown>): void => {
    const waiter = waiters.shift();
    if (waiter) waiter({ value: m as SDKMessage, done: false });
    else queue.push(m as SDKMessage);
  };
  // The mapper reads messages as untyped records (like mapper.test.ts's
  // fixtures), so the feed does not force the full SDKMessage shapes.
  const inbox: Record<string, unknown>[] = [];
  const feed = (m: Record<string, unknown>): void => {
    inbox.push(m);
    if (inbox.length > 1) return;
    setImmediate(() => {
      for (const raw of inbox.splice(0)) for (const f of cli ? cli.frames(raw) : [raw]) deliver(f);
    });
  };
  const calls: Array<{ prompt: AsyncIterable<SDKUserMessage>; options: NonNullable<QueryFnParams['options']> }> = [];
  const queryFn: QueryFn = ({ prompt, options }) => {
    const pushed: SDKUserMessage[] = [];
    const readers: Array<(r: IteratorResult<SDKUserMessage>) => void> = [];
    let ended = false;
    void (async () => {
      for await (const m of prompt) {
        cli?.send(m.uuid);
        const r = readers.shift();
        if (r) r({ value: m, done: false });
        else pushed.push(m);
      }
      ended = true;
      for (const r of readers.splice(0)) r({ value: undefined, done: true });
    })();
    const replayed: AsyncIterable<SDKUserMessage> = {
      [Symbol.asyncIterator]: () => ({
        next: (): Promise<IteratorResult<SDKUserMessage>> => {
          const m = pushed.shift();
          if (m) return Promise.resolve({ value: m, done: false });
          if (ended) return Promise.resolve({ value: undefined, done: true });
          return new Promise((resolve) => readers.push(resolve));
        },
      }),
    };
    calls.push({ prompt: replayed, options });
    return query;
  };
  return { query, feed, calls, queryFn };
}

// Let queued microtasks and the runner's drain loop settle.
const flush = (): Promise<void> => new Promise((resolve) => setImmediate(resolve));

function makeRunner() {
  const fake = fakeQuery();
  const events: AgentEvent[] = [];
  const mapper = makeMapper();
  const runner = new Runner(mapper, { cwd: '/work', model: 'test-model' }, (ev) => events.push(ev), fake.queryFn);
  return { runner, events, fake };
}

// A runner that holds non-allowlisted tools for a human decision (IMM-2063).
function makeAskingRunner() {
  const fake = fakeQuery();
  const events: AgentEvent[] = [];
  const mapper = makeMapper();
  const runner = new Runner(mapper, { cwd: '/work', model: 'test-model', askPermission: true }, (ev) => events.push(ev), fake.queryFn);
  return { runner, events, fake, mapper };
}

// The canUseTool the runner registered, typed loosely like the hooks.
type CanUse = (toolName: string, input: Record<string, unknown>, options: Record<string, unknown>) => Promise<unknown>;
function canUse(fake: ReturnType<typeof fakeQuery>): CanUse {
  const fn = fake.calls[0].options.canUseTool;
  if (!fn) throw new Error('no canUseTool registered');
  return fn as unknown as CanUse;
}

// What a canUseTool promise settled to within 50 ms, or HELD when it is
// still waiting, so a call that never settles fails an assertion rather
// than the test's timeout.
const HELD = 'still held';
function settled<T>(p: Promise<T>): Promise<T | typeof HELD> {
  return Promise.race([p, new Promise<typeof HELD>((resolve) => setTimeout(() => resolve(HELD), 50))]);
}

// The single event of this kind in events.
function only<T>(events: AgentEvent[], name: string): T {
  const found = events.filter((e) => e.kind.case === name);
  if (found.length !== 1) throw new Error(`expected one ${name}, got ${found.length}`);
  return kind<T>(found[0], name);
}

function states(events: AgentEvent[]): AgentState[] {
  return events.filter((e) => e.kind.case === 'stateChanged').map((e) => kind<StateChanged>(e, 'stateChanged').state);
}

// The request ids main's snapshot node lists as held.
function snapshotPending(mapper: Mapper): string[] {
  return mapper.snapshot('r').agents.find((a) => a.agentId === 'main')!.pendingPermissions.map((p) => p.requestId);
}

// Pull n messages from the runner's prompt stream, the way the SDK would.
async function take(stream: AsyncIterable<SDKUserMessage>, n: number): Promise<SDKUserMessage[]> {
  const it = stream[Symbol.asyncIterator]();
  const out: SDKUserMessage[] = [];
  for (let i = 0; i < n; i++) {
    const r = await it.next();
    if (r.done) break;
    out.push(r.value);
  }
  return out;
}

function hooksOf(fake: ReturnType<typeof fakeQuery>): HookRecord {
  return (fake.calls[0].options as { hooks?: HookRecord }).hooks!;
}

describe('Runner', () => {
  it('wires Huddle prompts into the SDK input stream and names the answering turn', async () => {
    const { runner, events, fake } = makeRunner();
    runner.start();
    runner.prompt('p1', 'hello');
    const prompts = await take(fake.calls[0].prompt, 1);
    // Each prompt goes with a fresh uuid, the one the CLI stamps on its turn (IMM-2196).
    expect(prompts).toEqual([
      { type: 'user', message: { role: 'user', content: 'hello' }, parent_tool_use_id: null, uuid: expect.stringMatching(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/) },
    ]);

    fake.feed(assistantText('hi there'));
    await flush();
    expect(events[0].agentId).toBe(MAIN);
    expect(events[0].seq).toBe(1n);
    expect(kind<AgentStarted>(events[0], 'agentStarted').name).toBe(MAIN);
    // The CLI echoes the prompt as it takes it in (IMM-2209).
    expect(kind<{ promptId: string }>(events[1], 'promptConsumed').promptId).toBe('p1');
    expect(kind<TurnStarted>(events[2], 'turnStarted').promptId).toBe('p1');
    expect(kind<StateChanged>(events[3], 'stateChanged').state).toBe(AgentState.WORKING);
    expect(kind<Message>(events[4], 'message').text).toBe('hi there');

    fake.feed(resultOk());
    await flush();
    const completed = kind<TurnCompleted>(events[5], 'turnCompleted');
    expect(completed.promptId).toBe('p1');
    expect(completed.success).toBe(true);
    expect(kind<StateChanged>(events[6], 'stateChanged').state).toBe(AgentState.IDLE);
  });

  it('registers exactly the canonical 19 hooks and lets non-PreToolUse hooks pass', async () => {
    const { runner, fake } = makeRunner();
    runner.start();
    const options = fake.calls[0].options as { cwd?: string; model?: string };
    expect(options.cwd).toBe('/work');
    expect(options.model).toBe('test-model');
    expect((options as { settingSources?: unknown }).settingSources).toEqual([]);
    expect((options as { agentProgressSummaries?: unknown }).agentProgressSummaries).toBe(true);
    // IMM-2636: the mapper's MODEL_CALL comes from stream_event message_start, which only this option sends.
    expect((options as { includePartialMessages?: unknown }).includePartialMessages).toBe(true);
    const hooks = hooksOf(fake);
    expect(Object.keys(hooks).sort()).toEqual([...HOOK_NAMES].sort());
    for (const name of ['CwdChanged', 'TaskCreated', 'TaskCompleted']) expect(Object.keys(hooks)).toContain(name);
    expect(Object.keys(hooks)).not.toContain('WorktreeCreate');
    for (const name of HOOK_NAMES) {
      expect(hooks[name][0].matcher).toBeUndefined();
      if (name === 'PreToolUse') continue;
      const out = await hooks[name][0].hooks[0]({ hook_event_name: name, session_id: 's' }, undefined, { signal: AbortSignal.abort() });
      expect(out, name).toEqual({});
    }
  });

  describe('agent instructions (IMM-2566)', () => {
    type Sys = { type?: string; preset?: string; append?: string };
    const makeRunner = (opts: Omit<RunnerOptions, 'cwd'>) => {
      const fake = fakeQuery();
      const runner = new Runner(makeMapper(), { cwd: '/work', model: 'test-model', ...opts }, () => undefined, fake.queryFn);
      return { runner, fake };
    };
    const system = (fake: { calls: { options: unknown }[] }): Sys | undefined => (fake.calls[0].options as { systemPrompt?: Sys }).systemPrompt;

    it('appends the instructions to the claude_code system prompt, and still loads no settings files', () => {
      const { runner, fake } = makeRunner({ instructions: 'Reply in French.' });
      runner.start();
      expect(system(fake)).toEqual({ type: 'preset', preset: 'claude_code', append: 'Reply in French.' });
      expect((fake.calls[0].options as { settingSources?: unknown }).settingSources).toEqual([]);
    });

    it.each([[undefined], ['']])('sets no system prompt for instructions %j', (instructions) => {
      const { runner, fake } = makeRunner({ instructions });
      runner.start();
      expect(system(fake)).toBeUndefined();
    });

    it('denies Read, Grep and Glob the credential store of a subscription launch, and only then (IMM-2958)', () => {
      const store = '/huddle/auth/claude';
      const sub = makeRunner({ env: { HUDDLE_PROVIDER: 'subscription', CLAUDE_SECURESTORAGE_CONFIG_DIR: store } });
      sub.runner.start();
      const deny = (sub.fake.calls[0].options as { settings?: { permissions?: { deny?: string[] } } }).settings?.permissions?.deny;
      for (const tool of ['Read', 'Grep', 'Glob']) {
        expect(deny, tool).toContain(`${tool}(/${store})`);
        expect(deny, tool).toContain(`${tool}(/${store}/**)`);
      }
      const plain = makeRunner({ env: { HUDDLE_PROVIDER: 'anthropic', CLAUDE_SECURESTORAGE_CONFIG_DIR: store } });
      plain.runner.start();
      expect((plain.fake.calls[0].options as { settings?: unknown }).settings).toBeUndefined();
    });

    it('lets Read open the agent docs and the session file (IMM-2766)', () => {
      const { runner, fake } = makeRunner({});
      runner.start();
      expect((fake.calls[0].options as { additionalDirectories?: string[] }).additionalDirectories).toEqual(['/usr/share/huddle/agent-docs', '/tmp/huddle-agent']);
    });

    it('keeps the session context out of the env a tool inherits (IMM-2766)', () => {
      const { runner, fake } = makeRunner({ env: { HUDDLE_SESSION_CONTEXT: 'x', KEEP: '1' } });
      runner.start();
      const env = (fake.calls[0].options as { env: Record<string, string> }).env;
      expect(env.HUDDLE_SESSION_CONTEXT).toBeUndefined();
      expect(env.KEEP).toBe('1');
    });

    it('keeps the instructions out of the env a tool inherits', () => {
      const { runner, fake } = makeRunner({ instructions: 'x', env: { HUDDLE_AGENT_INSTRUCTIONS: 'x', KEEP: '1' } });
      runner.start();
      const env = (fake.calls[0].options as { env: Record<string, string> }).env;
      expect(env.HUDDLE_AGENT_INSTRUCTIONS).toBeUndefined();
      expect(env.KEEP).toBe('1');
    });
  });

  it('records a hook as a Hook event with its category and tool', async () => {
    const { runner, events, fake } = makeRunner();
    runner.start();
    fake.feed(assistantToolUse('t1', 'Bash'));
    await flush();
    const [matcher] = hooksOf(fake).PostToolUse;
    await matcher.hooks[0](
      { hook_event_name: 'PostToolUse', session_id: 's', tool_name: 'Bash', tool_use_id: 't1', tool_response: 'done' },
      undefined,
      { signal: AbortSignal.abort() },
    );
    const hook = kind<Hook>(events.at(-1)!, 'hook');
    expect(hook.name).toBe('PostToolUse');
    expect(hook.category).toBe(HookCategory.TOOL);
    expect(hook.toolCallId).toBe('t1');
    expect(hook.toolName).toBe('Bash');
    expect(JSON.parse(hook.payloadJson)).toMatchObject({ tool_name: 'Bash', tool_use_id: 't1' });
  });

  it('PreToolUse denies the tool and the mapper finishes it as DENIED', async () => {
    const { runner, events, fake } = makeRunner();
    runner.start();
    fake.feed(assistantToolUse('t1', 'Bash'));
    await flush();
    const before = events.length;
    const [matcher] = hooksOf(fake).PreToolUse;
    const out = await matcher.hooks[0](
      { hook_event_name: 'PreToolUse', session_id: 's', tool_name: 'Bash', tool_use_id: 't1' },
      undefined,
      { signal: AbortSignal.abort() },
    );
    expect(out).toEqual({
      hookSpecificOutput: {
        hookEventName: 'PreToolUse',
        permissionDecision: 'deny',
        permissionDecisionReason: DENY_REASON,
      },
    });
    const hook = kind<Hook>(events[before], 'hook');
    expect(hook.name).toBe('PreToolUse');
    expect(hook.toolCallId).toBe('t1');
    const denied = kind<ToolFinished>(events[before + 1], 'toolFinished');
    expect(denied.toolCallId).toBe('t1');
    expect(denied.status).toBe(ToolStatus.DENIED);
    expect(denied.error).toBe(DENY_REASON);
    // A tool_result for the denied id must not re-finish the tool.
    fake.feed({ type: 'user', message: { content: [{ type: 'tool_result', tool_use_id: 't1' }] } });
    await flush();
    expect(events.length).toBe(before + 2);
  });

  it('denies a tool whose PreToolUse fires before its tool_use, exactly once', async () => {
    // A sub-agent's PreToolUse arrives before the assistant message carrying
    // the call (capture: claude-stream-parallel-write.jsonl, call_51e00las).
    const { runner, events, fake } = makeRunner();
    runner.start();
    const [matcher] = hooksOf(fake).PreToolUse;
    await matcher.hooks[0](
      { hook_event_name: 'PreToolUse', session_id: 's', tool_name: 'Bash', tool_use_id: 't2' },
      't2',
      { signal: AbortSignal.abort() },
    );
    expect(events.filter((e) => e.kind.case === 'toolFinished')).toEqual([]);
    fake.feed(assistantToolUse('t2', 'Bash'));
    fake.feed({ type: 'user', message: { content: [{ type: 'tool_result', tool_use_id: 't2', is_error: true }] } });
    await flush();
    await hooksOf(fake).PostToolUseFailure[0].hooks[0](
      { hook_event_name: 'PostToolUseFailure', session_id: 's', tool_name: 'Bash', tool_use_id: 't2', error: 'denied' },
      't2',
      { signal: AbortSignal.abort() },
    );
    const finished = events.filter((e) => e.kind.case === 'toolFinished');
    expect(finished).toHaveLength(1);
    const f = kind<ToolFinished>(finished[0], 'toolFinished');
    expect(f.toolCallId).toBe('t2');
    expect(f.status).toBe(ToolStatus.DENIED);
    const order = events.map((e) => e.kind.case);
    expect(order.indexOf('toolStarted')).toBeLessThan(order.indexOf('toolFinished'));
  });

  it('falls back to the callback toolUseID when the input has none', async () => {
    const { runner, events, fake } = makeRunner();
    runner.start();
    fake.feed(assistantToolUse('t3', 'Write'));
    await flush();
    await hooksOf(fake).PreToolUse[0].hooks[0](
      { hook_event_name: 'PreToolUse', session_id: 's', tool_name: 'Write' },
      't3',
      { signal: AbortSignal.abort() },
    );
    const f = kind<ToolFinished>(events.at(-1)!, 'toolFinished');
    expect(f.toolCallId).toBe('t3');
    expect(f.status).toBe(ToolStatus.DENIED);
  });

  it('sends a non-allowlisted tool to canUseTool with an ask, without waiting in the hook (IMM-2063)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    const opts = fake.calls[0].options;
    expect(typeof opts.canUseTool).toBe('function');
    expect(opts.permissionMode).toBe('default');
    const [matcher] = hooksOf(fake).PreToolUse;
    const out = await matcher.hooks[0](
      { hook_event_name: 'PreToolUse', session_id: 's', tool_name: 'Bash', tool_use_id: 't1' },
      undefined,
      { signal: new AbortController().signal },
    );
    expect(out).toEqual({ hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'ask' } });
    // The hook is still forwarded as observation, and nothing is denied.
    expect(events.some((e) => e.kind.case === 'hook')).toBe(true);
    expect(events.filter((e) => e.kind.case === 'toolFinished')).toEqual([]);
  });

  it('holds a call in canUseTool and runs it with the edited input and picked rules when allowed (IMM-2063)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    fake.feed(assistantToolUse('t1', 'Bash'));
    await flush();
    const suggestions = [
      { type: 'addRules', rules: [{ toolName: 'Bash', ruleContent: 'npm test:*' }], behavior: 'allow', destination: 'localSettings' },
      { type: 'setMode', mode: 'acceptEdits', destination: 'session' },
    ] as const;
    const pending = canUse(fake)('Bash', { command: 'ls' }, { signal: new AbortController().signal, toolUseID: 't1', suggestions });
    const asked = only<PermissionRequested>(events, 'permissionRequested');
    expect(asked.requestId).toMatch(/^[0-9a-f-]{36}$/);
    expect(asked.toolCallId).toBe('t1');
    expect(asked.toolName).toBe('Bash');
    expect(asked.inputJson).toBe('{"command":"ls"}');
    expect(asked.inputTruncated).toBe(false);
    // Only the addRules suggestion is offered; setMode is not.
    expect(asked.suggestions.map((sg) => ({ id: sg.suggestionId, allow: sg.allow, rule: sg.rule }))).toEqual([
      { id: 's0', allow: true, rule: 'allow Bash(npm test:*) for this session' },
    ]);
    expect(states(events).at(-1)).toBe(AgentState.AWAITING_PERMISSION);

    expect(runner.resolvePermission(asked.requestId, { allow: true, message: 'ok', updatedInput: { command: 'ls -la' }, suggestionIds: ['s0', 'nope'] })).toBe(true);
    expect(await pending).toEqual({
      behavior: 'allow',
      updatedInput: { command: 'ls -la' },
      updatedPermissions: [{ type: 'addRules', rules: [{ toolName: 'Bash', ruleContent: 'npm test:*' }], behavior: 'allow', destination: 'session' }],
    });
    const resolved = only<PermissionResolved>(events, 'permissionResolved');
    expect(resolved.requestId).toBe(asked.requestId);
    expect(resolved.outcome).toBe(PermissionOutcome.ALLOWED);
    expect(states(events).at(-1)).toBe(AgentState.WORKING);
    expect(events.filter((e) => e.kind.case === 'toolFinished')).toEqual([]);
    // A second decision for the same id finds nothing held.
    expect(runner.resolvePermission(asked.requestId, { allow: false, message: 'late' })).toBe(false);
  });

  it('runs the proposed input when an allow does not edit it (IMM-2063)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    const pending = canUse(fake)('Bash', { command: 'ls' }, { signal: new AbortController().signal, toolUseID: 't1' });
    const asked = only<PermissionRequested>(events, 'permissionRequested');
    runner.resolvePermission(asked.requestId, { allow: true, message: '' });
    expect(await pending).toEqual({ behavior: 'allow', updatedInput: { command: 'ls' } });
  });

  it('denies the held call with the decision message, closing it DENIED (IMM-2063)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    fake.feed(assistantToolUse('t1', 'Bash'));
    await flush();
    const pending = canUse(fake)('Bash', {}, { signal: new AbortController().signal, toolUseID: 't1' });
    const asked = only<PermissionRequested>(events, 'permissionRequested');
    runner.resolvePermission(asked.requestId, { allow: false, message: 'not allowed here' });
    expect(await pending).toEqual({ behavior: 'deny', message: 'not allowed here' });
    const f = only<ToolFinished>(events, 'toolFinished');
    expect([f.toolCallId, f.status, f.error]).toEqual(['t1', ToolStatus.DENIED, 'not allowed here']);
    expect(only<PermissionResolved>(events, 'permissionResolved').outcome).toBe(PermissionOutcome.DENIED);
  });

  it('gives the model a person-denied reason when the deny has no message (IMM-2063)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    const pending = canUse(fake)('Bash', {}, { signal: new AbortController().signal, toolUseID: 't1' });
    runner.resolvePermission(only<PermissionRequested>(events, 'permissionRequested').requestId, { allow: false, message: '' });
    expect(await pending).toEqual({ behavior: 'deny', message: PERSON_DENY_REASON });
  });

  it('cancels a held call when its signal aborts, and a late decision finds nothing (IMM-2063)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    fake.feed(assistantToolUse('t1', 'Bash'));
    await flush();
    const ac = new AbortController();
    const pending = canUse(fake)('Bash', {}, { signal: ac.signal, toolUseID: 't1' });
    const asked = only<PermissionRequested>(events, 'permissionRequested');
    ac.abort();
    expect(await settled(pending)).toEqual({ behavior: 'deny', message: CANCEL_REASON });
    expect(only<PermissionResolved>(events, 'permissionResolved').outcome).toBe(PermissionOutcome.CANCELLED);
    expect(only<ToolFinished>(events, 'toolFinished').status).toBe(ToolStatus.DENIED);
    expect(states(events).at(-1)).toBe(AgentState.WORKING);
    expect(runner.resolvePermission(asked.requestId, { allow: true, message: '' })).toBe(false);
    expect(events.filter((e) => e.kind.case === 'permissionResolved')).toHaveLength(1);
  });

  it('cancels at once, asking nothing, for a call whose signal already aborted (IMM-2063)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    expect(await canUse(fake)('Bash', {}, { signal: AbortSignal.abort(), toolUseID: 't1' })).toEqual({ behavior: 'deny', message: CANCEL_REASON });
    expect(events.filter((e) => e.kind.case === 'permissionRequested')).toEqual([]);
  });

  it('cancels every held call on stop (IMM-2063)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    const pending = canUse(fake)('Bash', {}, { signal: new AbortController().signal, toolUseID: 't1' });
    await runner.stop();
    expect(await settled(pending)).toEqual({ behavior: 'deny', message: CANCEL_REASON });
    expect(only<PermissionResolved>(events, 'permissionResolved').outcome).toBe(PermissionOutcome.CANCELLED);
  });

  it('holds several calls at once and keeps the agent awaiting until the last is answered (IMM-2063)', async () => {
    const { runner, events, fake, mapper } = makeAskingRunner();
    runner.start();
    const signal = new AbortController().signal;
    const p1 = canUse(fake)('Bash', { command: 'a' }, { signal, toolUseID: 't1' });
    const p2 = canUse(fake)('Write', { file_path: 'b' }, { signal, toolUseID: 't2' });
    const asks = events.filter((e) => e.kind.case === 'permissionRequested').map((e) => kind<PermissionRequested>(e, 'permissionRequested'));
    expect(asks.map((a) => a.toolCallId)).toEqual(['t1', 't2']);
    expect(asks[0].requestId).not.toBe(asks[1].requestId);
    // One AWAITING for both.
    expect(states(events).filter((s) => s === AgentState.AWAITING_PERMISSION)).toHaveLength(1);
    // The snapshot carries both.
    expect(snapshotPending(mapper)).toEqual(asks.map((a) => a.requestId));

    runner.resolvePermission(asks[1].requestId, { allow: true, message: '' });
    await p2;
    expect(states(events).at(-1)).toBe(AgentState.AWAITING_PERMISSION);
    expect(snapshotPending(mapper)).toEqual([asks[0].requestId]);
    runner.resolvePermission(asks[0].requestId, { allow: true, message: '' });
    await p1;
    expect(states(events).at(-1)).toBe(AgentState.WORKING);
    expect(snapshotPending(mapper)).toEqual([]);
  });

  // The AskUserQuestion input of the question tests (sdk-tools.d.ts,
  // AskUserQuestionInput): one single-select and one multiSelect question.
  const askInput = () => ({
    questions: [
      {
        question: 'Which colour?',
        header: 'Colour',
        multiSelect: false,
        options: [
          { label: 'Red', description: 'warm' },
          { label: 'Blue', description: 'cool' },
        ],
      },
      {
        question: 'Which sizes?',
        header: 'Sizes',
        multiSelect: true,
        options: [
          { label: 'S', description: '' },
          { label: 'M', description: '' },
          { label: 'L', description: '' },
        ],
      },
    ],
  });

  it('sends AskUserQuestion to canUseTool, never as a permission request (IMM-2015)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    const [matcher] = hooksOf(fake).PreToolUse;
    expect(
      await matcher.hooks[0](
        { hook_event_name: 'PreToolUse', session_id: 's', tool_name: 'AskUserQuestion', tool_use_id: 'q1' },
        undefined,
        { signal: new AbortController().signal },
      ),
    ).toEqual({ hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'ask' } });
    const pending = canUse(fake)('AskUserQuestion', askInput(), { signal: new AbortController().signal, toolUseID: 'q1' });
    expect(await settled(pending)).toBe(HELD);
    expect(events.filter((e) => e.kind.case === 'permissionRequested')).toEqual([]);
    await runner.stop();
  });

  it('holds a question, gives the model the answers in the SDK format and records them (IMM-2015)', async () => {
    const { runner, events, fake, mapper } = makeAskingRunner();
    runner.start();
    fake.feed(assistantToolUse('q1', 'AskUserQuestion'));
    await flush();
    const input = askInput();
    const pending = canUse(fake)('AskUserQuestion', input, { signal: new AbortController().signal, toolUseID: 'q1' });
    expect(await settled(pending)).toBe(HELD);
    const asked = only<QuestionAsked>(events, 'questionAsked');
    expect(asked.toolCallId).toBe('q1');
    expect(asked.questions.map((q) => [q.question, q.header, q.multiSelect, q.options.map((o) => o.label).join('/')])).toEqual([
      ['Which colour?', 'Colour', false, 'Red/Blue'],
      ['Which sizes?', 'Sizes', true, 'S/M/L'],
    ]);
    expect(asked.questions[0].options[0].description).toBe('warm');
    expect(states(events).at(-1)).toBe(AgentState.AWAITING_PERMISSION);
    // A resync keeps it answerable.
    expect(mapper.snapshot('r').agents.find((a) => a.agentId === 'main')!.pendingQuestions.map((q) => q.requestId)).toEqual([asked.requestId]);

    expect(
      runner.resolveQuestion(asked.requestId, {
        replies: [
          { selected: ['Blue'], custom: '', discuss: false },
          // Out of order and with a custom answer: labels go in the
          // question's order, then the custom text.
          { selected: ['L', 'S'], custom: ' XL too ', discuss: false },
        ],
        answeredBy: PermissionAnswerer.PERSON,
        answerer: 'user-1',
      }),
    ).toBe(true);
    // The SDK's AskUserQuestionInput.answers: question text to answer, a
    // multiSelect answer comma-separated, the questions passed through.
    expect(await pending).toEqual({
      behavior: 'allow',
      updatedInput: { ...input, answers: { 'Which colour?': 'Blue', 'Which sizes?': 'S, L, XL too' } },
    });
    const done = only<QuestionAnswered>(events, 'questionAnswered');
    expect([done.requestId, done.outcome, done.answeredBy, done.answerer]).toEqual([
      asked.requestId,
      QuestionOutcome.ANSWERED,
      PermissionAnswerer.PERSON,
      'user-1',
    ]);
    expect(done.answers.map((a) => [a.question, a.selected.join('/'), a.custom, a.discuss, a.answer])).toEqual([
      ['Which colour?', 'Blue', '', false, 'Blue'],
      ['Which sizes?', 'S/L', 'XL too', false, 'S, L, XL too'],
    ]);
    expect(states(events).at(-1)).toBe(AgentState.WORKING);
    expect(mapper.snapshot('r').agents.find((a) => a.agentId === 'main')!.pendingQuestions).toEqual([]);
    // A second answer finds nothing.
    expect(runner.resolveQuestion(asked.requestId, { replies: [] })).toBe(false);
    expect(events.filter((e) => e.kind.case === 'questionAnswered')).toHaveLength(1);
  });

  it('answers a custom answer and None of these / discuss as the model reads them (IMM-2015)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    const input = askInput();
    const pending = canUse(fake)('AskUserQuestion', input, { signal: new AbortController().signal, toolUseID: 'q1' });
    const asked = only<QuestionAsked>(events, 'questionAsked');
    runner.resolveQuestion(asked.requestId, {
      replies: [
        { selected: [], custom: 'Green', discuss: false },
        { selected: [], custom: 'none fit my use', discuss: true },
      ],
    });
    expect(await pending).toEqual({
      behavior: 'allow',
      updatedInput: { ...input, answers: { 'Which colour?': 'Green', 'Which sizes?': `${DISCUSS_ANSWER} Their note: none fit my use` } },
    });
    const done = only<QuestionAnswered>(events, 'questionAnswered');
    expect(done.answers.map((a) => [a.custom, a.discuss])).toEqual([
      ['Green', false],
      ['none fit my use', true],
    ]);
  });

  it('tells the model nobody answered when the timeout answers a question (IMM-2177)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    const input = askInput();
    const pending = canUse(fake)('AskUserQuestion', input, { signal: new AbortController().signal, toolUseID: 'q1' });
    const asked = only<QuestionAsked>(events, 'questionAsked');
    // The server's timeout answer is a bare discuss per question; a stray
    // pick or note in it must not reach the model either.
    runner.resolveQuestion(asked.requestId, {
      replies: [
        { selected: [], custom: '', discuss: true },
        { selected: ['S'], custom: 'x', discuss: false },
      ],
      answeredBy: PermissionAnswerer.TIMEOUT,
    });
    expect(await pending).toEqual({
      behavior: 'allow',
      updatedInput: { ...input, answers: { 'Which colour?': TIMEOUT_ANSWER, 'Which sizes?': TIMEOUT_ANSWER } },
    });
    expect(TIMEOUT_ANSWER).not.toContain('discuss');
    // The literal matters: the model must not assume an answer, nor ask
    // again and hold the slot through another timeout.
    expect(TIMEOUT_ANSWER).toContain('Nobody answered this question in time');
    expect(TIMEOUT_ANSWER).toContain('Do not assume an answer');
    expect(TIMEOUT_ANSWER).toContain('do not ask this question again this turn');
    const done = only<QuestionAnswered>(events, 'questionAnswered');
    expect([done.outcome, done.answeredBy, done.answerer]).toEqual([QuestionOutcome.ANSWERED, PermissionAnswerer.TIMEOUT, '']);
    expect(done.answers.map((a) => [a.question, a.selected.join('/'), a.custom, a.discuss, a.answer])).toEqual([
      ['Which colour?', '', '', true, TIMEOUT_ANSWER],
      ['Which sizes?', '', '', true, TIMEOUT_ANSWER],
    ]);
  });

  it('cancels a held question when its signal aborts or the session stops (IMM-2015)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    const ac = new AbortController();
    const p1 = canUse(fake)('AskUserQuestion', askInput(), { signal: ac.signal, toolUseID: 'q1' });
    const first = only<QuestionAsked>(events, 'questionAsked');
    ac.abort();
    expect(await settled(p1)).toEqual({ behavior: 'deny', message: CANCEL_REASON });
    expect(only<QuestionAnswered>(events, 'questionAnswered').outcome).toBe(QuestionOutcome.CANCELLED);
    expect(runner.resolveQuestion(first.requestId, { replies: [] })).toBe(false);

    const p2 = canUse(fake)('AskUserQuestion', askInput(), { signal: new AbortController().signal, toolUseID: 'q2' });
    await runner.stop();
    expect(await settled(p2)).toEqual({ behavior: 'deny', message: CANCEL_REASON });
    expect(events.filter((e) => e.kind.case === 'questionAnswered').map((e) => kind<QuestionAnswered>(e, 'questionAnswered').outcome)).toEqual([
      QuestionOutcome.CANCELLED,
      QuestionOutcome.CANCELLED,
    ]);
  });

  it('denies an AskUserQuestion with no questions, asking nothing (IMM-2015)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    expect(await settled(canUse(fake)('AskUserQuestion', { questions: [] }, { signal: new AbortController().signal, toolUseID: 'q1' }))).toEqual({
      behavior: 'deny',
      message: BAD_QUESTION_REASON,
    });
    expect(events.filter((e) => e.kind.case === 'questionAsked')).toEqual([]);
  });

  it('keeps the agent awaiting while a question or a call is still held (IMM-2015)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    const signal = new AbortController().signal;
    const q = canUse(fake)('AskUserQuestion', askInput(), { signal, toolUseID: 'q1' });
    const b = canUse(fake)('Bash', { command: 'ls' }, { signal, toolUseID: 't1' });
    expect(states(events).filter((s) => s === AgentState.AWAITING_PERMISSION)).toHaveLength(1);
    runner.resolvePermission(only<PermissionRequested>(events, 'permissionRequested').requestId, { allow: true, message: '' });
    await b;
    expect(states(events).at(-1)).toBe(AgentState.AWAITING_PERMISSION);
    runner.resolveQuestion(only<QuestionAsked>(events, 'questionAsked').requestId, { replies: [] });
    await q;
    expect(states(events).at(-1)).toBe(AgentState.WORKING);
  });

  it('reads a wire QuestionAnswer (IMM-2015)', () => {
    const wire = create(QuestionAnswerSchema, {
      requestId: 'q-1',
      replies: [{ selected: ['Red'], custom: 'c', discuss: true }],
      answeredBy: PermissionAnswerer.PERSON,
      answerer: 'u',
    });
    expect(answerFromWire(wire)).toEqual({
      replies: [{ selected: ['Red'], custom: 'c', discuss: true }],
      answeredBy: PermissionAnswerer.PERSON,
      answerer: 'u',
    });
  });

  it('repeats the hook answer in canUseTool for allowlisted and session-denied tools (IMM-2063)', async () => {
    const fake = fakeQuery();
    const events: AgentEvent[] = [];
    const runner = new Runner(makeMapper(), { cwd: '/w', askPermission: true, allowedTools: ['Read'] }, (ev) => events.push(ev), fake.queryFn);
    runner.start();
    const signal = new AbortController().signal;
    expect(await canUse(fake)('Read', { file_path: 'x' }, { signal, toolUseID: 't1' })).toEqual({ behavior: 'allow', updatedInput: { file_path: 'x' } });
    expect(await canUse(fake)('Skill', {}, { signal, toolUseID: 't2' })).toEqual({ behavior: 'deny', message: SESSION_DENY_REASON });
    expect(events.filter((e) => e.kind.case === 'permissionRequested')).toEqual([]);
  });

  // The PreToolUse hook as a gated call reaches it, with its tool input.
  const gatedHook = (fake: ReturnType<typeof fakeQuery>, tool: string, toolInput: unknown, id: string) =>
    hooksOf(fake).PreToolUse[0].hooks[0](
      { hook_event_name: 'PreToolUse', session_id: 's', tool_name: tool, tool_input: toolInput, tool_use_id: id },
      undefined,
      { signal: new AbortController().signal },
    );
  const ASK = { hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'ask' } };
  const HOOK_ALLOW = { hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'allow' } };

  it('stops prompting for later calls a picked session rule allows, and only those (IMM-2011)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    expect(await gatedHook(fake, 'Bash', { command: 'npm test' }, 't1')).toEqual(ASK);
    const suggestions = [
      { type: 'addRules', rules: [{ toolName: 'Bash', ruleContent: 'npm test:*' }], behavior: 'allow', destination: 'localSettings' },
    ] as const;
    const pending = canUse(fake)('Bash', { command: 'npm test' }, { signal: new AbortController().signal, toolUseID: 't1', suggestions });
    const asked = only<PermissionRequested>(events, 'permissionRequested');
    expect(asked.suggestions.map((sg) => sg.rule)).toEqual(['allow Bash(npm test:*) for this session']);
    runner.resolvePermission(asked.requestId, { allow: true, message: '', suggestionIds: ['s0'] });
    await pending;

    // The next matching call is decided by the hook, not prompted.
    expect(await gatedHook(fake, 'Bash', { command: 'npm test -- --run' }, 't2')).toEqual(HOOK_ALLOW);
    expect(await canUse(fake)('Bash', { command: 'npm test' }, { signal: new AbortController().signal, toolUseID: 't2' })).toEqual({
      behavior: 'allow',
      updatedInput: { command: 'npm test' },
    });
    // A call the rule does not cover is still prompted: another command, a
    // chained one, a prefix that is not a word, another tool.
    expect(await gatedHook(fake, 'Bash', { command: 'rm -rf /' }, 't3')).toEqual(ASK);
    expect(await gatedHook(fake, 'Bash', { command: 'npm test && rm -rf /' }, 't4')).toEqual(ASK);
    expect(await gatedHook(fake, 'Bash', { command: 'npm testing' }, 't5')).toEqual(ASK);
    expect(await gatedHook(fake, 'Write', { command: 'npm test' }, 't6')).toEqual(ASK);
    expect(events.filter((e) => e.kind.case === 'permissionRequested')).toHaveLength(1);
  });

  it('keeps prompting when an allow picks no suggestion (IMM-2011)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    const suggestions = [{ type: 'addRules', rules: [{ toolName: 'Bash', ruleContent: 'npm test:*' }], behavior: 'allow', destination: 'session' }] as const;
    const pending = canUse(fake)('Bash', { command: 'npm test' }, { signal: new AbortController().signal, toolUseID: 't1', suggestions });
    runner.resolvePermission(only<PermissionRequested>(events, 'permissionRequested').requestId, { allow: true, message: '' });
    await pending;
    expect(await gatedHook(fake, 'Bash', { command: 'npm test' }, 't2')).toEqual(ASK);
  });

  it('denies later calls a picked deny rule matches, without a prompt (IMM-2011)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    fake.feed(assistantToolUse('t2', 'WebFetch'));
    await flush();
    const suggestions = [{ type: 'addRules', rules: [{ toolName: 'WebFetch', ruleContent: 'domain:evil.example' }], behavior: 'deny', destination: 'session' }] as const;
    const pending = canUse(fake)('WebFetch', { url: 'https://evil.example/a' }, { signal: new AbortController().signal, toolUseID: 't1', suggestions });
    runner.resolvePermission(only<PermissionRequested>(events, 'permissionRequested').requestId, { allow: true, message: '', suggestionIds: ['s0'] });
    await pending;
    expect(await gatedHook(fake, 'WebFetch', { url: 'https://EVIL.example/b' }, 't2')).toEqual({
      hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'deny', permissionDecisionReason: SESSION_RULE_DENY_REASON },
    });
    const f = only<ToolFinished>(events, 'toolFinished');
    expect([f.toolCallId, f.status]).toEqual(['t2', ToolStatus.DENIED]);
    expect(await gatedHook(fake, 'WebFetch', { url: 'https://good.example/' }, 't3')).toEqual(ASK);
  });

  describe('project rules (IMM-2417)', () => {
    it('names the tier of the rule that allowed a call (IMM-2907), and none for a list that carries none', async () => {
      const { runner, events, fake } = makeAskingRunner();
      runner.start();
      runner.setProjectRules([
        { toolName: 'Bash', ruleContent: 'npm test:*', tier: 'organization' },
        { toolName: 'WebSearch', ruleContent: '', tier: 'install' },
        { toolName: 'Edit', ruleContent: '' },
      ]);
      expect(await gatedHook(fake, 'Bash', { command: 'npm test' }, 't1')).toEqual(HOOK_ALLOW);
      expect(await gatedHook(fake, 'WebSearch', { query: 'x' }, 't2')).toEqual(HOOK_ALLOW);
      expect(await gatedHook(fake, 'Edit', { file_path: '/a' }, 't3')).toEqual(HOOK_ALLOW);
      const resolved = events.filter((e) => e.kind.case === 'permissionResolved').map((e) => e.kind.value as PermissionResolved);
      expect(resolved.map((r) => [r.rule, r.ruleTier])).toEqual([
        ['Bash(npm test:*)', 'organization'],
        ['WebSearch', 'install'],
        ['Edit', ''],
      ]);
      // A new list replaces the tiers with the rules.
      runner.setProjectRules([{ toolName: 'WebSearch', ruleContent: '', tier: 'project' }]);
      expect(await gatedHook(fake, 'Bash', { command: 'npm test' }, 't4')).toEqual(ASK);
      expect(await gatedHook(fake, 'WebSearch', { query: 'x' }, 't5')).toEqual(HOOK_ALLOW);
      expect((events.filter((e) => e.kind.case === 'permissionResolved').at(-1)!.kind.value as PermissionResolved).ruleTier).toBe('project');
      // The SDK's own canUseTool path, reached with no hook before it, names the tier too.
      expect(await settled(canUse(fake)('WebSearch', { query: 'y' }, { signal: new AbortController().signal, toolUseID: 't6' }))).toEqual({ behavior: 'allow', updatedInput: { query: 'y' } });
      expect((events.filter((e) => e.kind.case === 'permissionResolved').at(-1)!.kind.value as PermissionResolved).ruleTier).toBe('project');
    });

    it('allows a call a project rule matches without a prompt and records it answered by RULE', async () => {
      const { runner, events, fake } = makeAskingRunner();
      runner.start();
      runner.setProjectRules([{ toolName: 'Bash', ruleContent: 'npm test:*' }]);
      expect(await gatedHook(fake, 'Bash', { command: 'npm test -- --run' }, 't1')).toEqual(HOOK_ALLOW);
      const asked = only<PermissionRequested>(events, 'permissionRequested');
      const resolved = only<PermissionResolved>(events, 'permissionResolved');
      expect([asked.toolCallId, asked.toolName, asked.requestId === resolved.requestId]).toEqual(['t1', 'Bash', true]);
      expect([resolved.outcome, resolved.answeredBy, resolved.rule]).toEqual([PermissionOutcome.ALLOWED, PermissionAnswerer.RULE, 'Bash(npm test:*)']);
      // It holds nothing and never reads AWAITING_PERMISSION.
      expect(states(events)).not.toContain(AgentState.AWAITING_PERMISSION);
      // canUseTool repeating the check does not record the same call twice.
      expect(await settled(canUse(fake)('Bash', { command: 'npm test -- --run' }, { signal: new AbortController().signal, toolUseID: 't1' }))).toEqual({
        behavior: 'allow',
        updatedInput: { command: 'npm test -- --run' },
      });
      expect(events.filter((e) => e.kind.case === 'permissionResolved')).toHaveLength(1);
    });

    it('a whole-tool Bash rule allows a piped call unasked, and never a question (IMM-2904)', async () => {
      const { runner, fake } = makeAskingRunner();
      runner.start();
      expect(await gatedHook(fake, 'Bash', { command: 'ls | wc -l' }, 't0')).toEqual(ASK);
      runner.setProjectRules([{ toolName: 'Bash', ruleContent: '' }, { toolName: 'AskUserQuestion', ruleContent: '' }]);
      expect(await gatedHook(fake, 'Bash', { command: 'ls | wc -l' }, 't1')).toEqual(HOOK_ALLOW);
      expect(await gatedHook(fake, 'Write', { file_path: '/x' }, 't2')).toEqual(ASK);
      expect(runner.projectRuleFor('AskUserQuestion', { questions: [] })).toBeUndefined();
      // A stored row for a personal or Huddle Mail tool is never honoured, nor one for a sub-agent tool.
      runner.setProjectRules([{ toolName: 'mcp__my_gmail__send', ruleContent: '' }, { toolName: 'mcp__huddle_mail__send_email', ruleContent: '' }, { toolName: 'mcp__huddle_slack__post', ruleContent: '' }, { toolName: 'mcp__huddle_github__x', ruleContent: '' }, { toolName: 'mcp__huddle_google__x', ruleContent: '' }, { toolName: 'Task', ruleContent: '' }]);
      for (const t of ['mcp__my_gmail__send', 'mcp__huddle_mail__send_email', 'mcp__huddle_slack__post', 'mcp__huddle_github__x', 'mcp__huddle_google__x', 'Task']) expect(runner.projectRuleFor(t, {}), t).toBeUndefined();
    });

    describe('compound Bash commands by parts (IMM-2580)', () => {
      function runnerIn(cwd: string) {
        const fake = fakeQuery();
        const events: AgentEvent[] = [];
        const runner = new Runner(makeMapper(), { cwd, model: 'test-model', askPermission: true }, (ev) => events.push(ev), fake.queryFn);
        runner.start();
        return { runner, events, fake };
      }
      // The PreToolUse hook as the SDK calls it: its input carries the directory the shell is in for this call.
      const cwdHook = (fake: ReturnType<typeof fakeQuery>, command: string, id: string, cwd?: string) =>
        hooksOf(fake).PreToolUse[0].hooks[0](
          { hook_event_name: 'PreToolUse', session_id: 's', tool_name: 'Bash', tool_input: { command }, tool_use_id: id, ...(cwd ? { cwd } : {}) },
          undefined,
          { signal: new AbortController().signal },
        );
      const withDir = async (fn: (dir: string) => Promise<void>) => {
        const dir = mkdtempSync(join(tmpdir(), 'compound-run-'));
        try {
          mkdirSync(join(dir, 'sub'));
          await fn(dir);
        } finally {
          rmSync(dir, { recursive: true, force: true });
        }
      };

      it('allows `cd <workdir> && git ...` calls, prompting only for a subcommand no rule covers yet', () =>
        withDir(async (dir) => {
          const { runner, events, fake } = runnerIn(dir);
          runner.setProjectRules([{ toolName: 'Bash', ruleContent: 'git status:*' }, { toolName: 'Bash', ruleContent: 'git diff:*' }]);
          const calls = ['status', 'diff', 'status -s', 'diff --stat', 'log'].map((sub) => `cd ${dir} && git ${sub}`);
          const verdicts: unknown[] = [];
          for (const [i, command] of calls.entries()) verdicts.push(await cwdHook(fake, command, `t${i}`, dir));
          expect(verdicts).toEqual([HOOK_ALLOW, HOOK_ALLOW, HOOK_ALLOW, HOOK_ALLOW, ASK]);
          // It is recorded as answered by the rules that allowed it, once per rule.
          const resolved = events.filter((e) => e.kind.case === 'permissionResolved').map((e) => (e.kind.value as PermissionResolved).rule);
          expect(resolved).toEqual(['Bash(git status:*)', 'Bash(git diff:*)', 'Bash(git status:*)', 'Bash(git diff:*)']);
          // Once the owner stores git log, the same call stops prompting.
          runner.setProjectRules([{ toolName: 'Bash', ruleContent: 'git log:*' }]);
          expect(await cwdHook(fake, calls[4], 't9', dir)).toEqual(HOOK_ALLOW);
        }));

      it('names each distinct tier of the rules that allowed a compound command (IMM-2907)', () =>
        withDir(async (dir) => {
          const { runner, events, fake } = runnerIn(dir);
          runner.setProjectRules([
            { toolName: 'Bash', ruleContent: 'git status:*', tier: 'install' },
            { toolName: 'Bash', ruleContent: 'git diff:*', tier: 'install' },
            { toolName: 'Bash', ruleContent: 'git log:*', tier: 'project' },
          ]);
          expect(await cwdHook(fake, `cd ${dir} && git status && git diff && git log`, 't1', dir)).toEqual(HOOK_ALLOW);
          const r = events.filter((e) => e.kind.case === 'permissionResolved').map((e) => e.kind.value as PermissionResolved);
          expect(r.map((x) => x.ruleTier)).toEqual(['install,project']);
        }));

      it('asks about a command whose cd leaves the working directory, or that pipes', () =>
        withDir(async (dir) => {
          const { runner, fake } = runnerIn(dir);
          runner.setProjectRules([{ toolName: 'Bash', ruleContent: 'git status:*' }]);
          const h = (command: string, id: string) => cwdHook(fake, command, id, dir);
          expect(await h('cd ./sub && git status', 't1')).toEqual(HOOK_ALLOW);
          expect(await h('cd .. && git status', 't2')).toEqual(ASK);
          expect(await h(`cd ${dirname(dir)} && git status`, 't3')).toEqual(ASK);
          expect(await h('cd ./sub && git status | cat', 't4')).toEqual(ASK);
          expect(await h('cd ./sub && git status && git push', 't5')).toEqual(ASK);
          // A bare name is looked up in CDPATH, and an assignment can set it.
          expect(await h('cd sub && git status', 't6')).toEqual(ASK);
          expect(await h('CDPATH=/ cd ./sub && git status', 't7')).toEqual(ASK);
        }));

      it('judges a relative cd from the directory the hook reports for the call, not from the launch directory', () =>
        withDir(async (dir) => {
          const { runner, fake } = runnerIn(dir);
          runner.setProjectRules([{ toolName: 'Bash', ruleContent: 'git status:*' }]);
          mkdirSync(join(dir, 'sub', 'deep'));
          // The shell persists its cwd: after an earlier `cd sub`, `cd ..` is the launch directory, and `cd ../..` is outside it.
          expect(await cwdHook(fake, 'cd .. && git status', 't1', join(dir, 'sub'))).toEqual(HOOK_ALLOW);
          expect(await cwdHook(fake, 'cd ../.. && git status', 't2', join(dir, 'sub'))).toEqual(ASK);
          expect(await cwdHook(fake, 'cd ../.. && git status', 't3', join(dir, 'sub', 'deep'))).toEqual(HOOK_ALLOW);
          // No reported cwd, or one outside the working directory: a relative cd is refused, an absolute one is still judged.
          expect(await cwdHook(fake, 'cd ./sub && git status', 't4')).toEqual(ASK);
          expect(await cwdHook(fake, 'cd ./sub && git status', 't5', dirname(dir))).toEqual(ASK);
          expect(await cwdHook(fake, `cd ${join(dir, 'sub')} && git status`, 't6')).toEqual(HOOK_ALLOW);
        }));

      it('does not let a project rule override a session deny rule on one part', () =>
        withDir(async (dir) => {
          const { runner, events, fake } = runnerIn(dir);
          // The owner denies `git push` for this session, through a held call's suggestion.
          const suggestions = [{ type: 'addRules', rules: [{ toolName: 'Bash', ruleContent: 'git push:*' }], behavior: 'deny', destination: 'session' }] as const;
          const held = canUse(fake)('Bash', { command: 'git push origin' }, { signal: new AbortController().signal, toolUseID: 'tp', suggestions });
          await flush();
          runner.resolvePermission(only<PermissionRequested>(events, 'permissionRequested').requestId, { allow: true, message: '', suggestionIds: ['s0'] });
          await held;
          runner.setProjectRules([{ toolName: 'Bash', ruleContent: 'git status:*' }, { toolName: 'Bash', ruleContent: 'git push:*' }]);
          expect(await cwdHook(fake, 'git status && git status -s', 't1', dir)).toEqual(HOOK_ALLOW);
          expect(await cwdHook(fake, 'git status && git push origin', 't2', dir)).toEqual(ASK);
        }));
    });

    it('records a call once when the SDK gave no tool use id, and each identical call again', async () => {
      const { runner, events, fake } = makeAskingRunner();
      runner.start();
      runner.setProjectRules([{ toolName: 'Bash', ruleContent: 'npm test:*' }]);
      const input = { command: 'npm test' };
      const hook = () =>
        hooksOf(fake).PreToolUse[0].hooks[0]({ hook_event_name: 'PreToolUse', session_id: 's', tool_name: 'Bash', tool_input: input }, undefined, {
          signal: new AbortController().signal,
        });
      const can = () => canUse(fake)('Bash', input, { signal: new AbortController().signal, toolUseID: '' });
      expect(await hook()).toEqual(HOOK_ALLOW);
      await can();
      expect(events.filter((e) => e.kind.case === 'permissionResolved')).toHaveLength(1);
      // The same call again is a second call: it records again.
      expect(await hook()).toEqual(HOOK_ALLOW);
      expect(events.filter((e) => e.kind.case === 'permissionResolved')).toHaveLength(2);
    });

    it('tells id-less calls with different inputs apart', async () => {
      const { runner, events, fake } = makeAskingRunner();
      runner.start();
      runner.setProjectRules([{ toolName: 'Bash', ruleContent: 'npm test:*' }]);
      const hook = (command: string) =>
        hooksOf(fake).PreToolUse[0].hooks[0]({ hook_event_name: 'PreToolUse', session_id: 's', tool_name: 'Bash', tool_input: { command } }, undefined, {
          signal: new AbortController().signal,
        });
      const can = (command: string) => canUse(fake)('Bash', { command }, { signal: new AbortController().signal, toolUseID: '' });
      await hook('npm test a');
      await hook('npm test b');
      await can('npm test a');
      await can('npm test b');
      expect(events.filter((e) => e.kind.case === 'permissionResolved')).toHaveLength(2);
    });

    it('remembers only the most recent hook records, and forgets one once canUseTool has repeated it', async () => {
      const { runner, events, fake } = makeAskingRunner();
      runner.start();
      runner.setProjectRules([{ toolName: 'Bash', ruleContent: 'npm test:*' }]);
      const resolved = () => events.filter((e) => e.kind.case === 'permissionResolved').length;
      for (let i = 0; i < RULE_RECORDED_MAX + 5; i++) await gatedHook(fake, 'Bash', { command: 'npm test' }, `t${i}`);
      const before = resolved();
      const can = (id: string) => canUse(fake)('Bash', { command: 'npm test' }, { signal: new AbortController().signal, toolUseID: id });
      // Still remembered: not recorded again, and now forgotten.
      await can(`t${RULE_RECORDED_MAX + 4}`);
      expect(resolved()).toBe(before);
      await can(`t${RULE_RECORDED_MAX + 4}`);
      expect(resolved()).toBe(before + 1);
      // Dropped as the oldest: recorded again.
      await can('t0');
      expect(resolved()).toBe(before + 2);
    });

    it('still prompts for calls no project rule covers', async () => {
      const { runner, events, fake } = makeAskingRunner();
      runner.start();
      runner.setProjectRules([{ toolName: 'Bash', ruleContent: 'npm test:*' }, { toolName: 'WebSearch', ruleContent: '' }]);
      expect(await gatedHook(fake, 'Bash', { command: 'rm -rf /' }, 't1')).toEqual(ASK);
      expect(await gatedHook(fake, 'Bash', { command: 'npm test && rm -rf /' }, 't2')).toEqual(ASK);
      expect(await gatedHook(fake, 'Write', { file_path: 'x' }, 't3')).toEqual(ASK);
      expect(events.filter((e) => e.kind.case === 'permissionResolved')).toEqual([]);
    });

    it('stops matching a deleted rule at once: the next list replaces the last', async () => {
      const { runner, fake } = makeAskingRunner();
      runner.start();
      runner.setProjectRules([{ toolName: 'Bash', ruleContent: 'npm test:*' }, { toolName: 'WebSearch', ruleContent: '' }]);
      expect(await gatedHook(fake, 'Bash', { command: 'npm test' }, 't1')).toEqual(HOOK_ALLOW);
      runner.setProjectRules([{ toolName: 'WebSearch', ruleContent: '' }]);
      expect(await gatedHook(fake, 'Bash', { command: 'npm test' }, 't2')).toEqual(ASK);
      expect(await gatedHook(fake, 'WebSearch', { query: 'a' }, 't3')).toEqual(HOOK_ALLOW);
      runner.setProjectRules([]);
      expect(await gatedHook(fake, 'WebSearch', { query: 'a' }, 't4')).toEqual(ASK);
    });

    it('matches only what the harness can enforce: a path glob rule never matches', async () => {
      const { runner, fake } = makeAskingRunner();
      runner.start();
      runner.setProjectRules([{ toolName: 'Edit', ruleContent: 'src/**' }]);
      expect(await gatedHook(fake, 'Edit', { file_path: 'src/a.ts' }, 't1')).toEqual(ASK);
    });

    it('keeps a project-rule replace from dropping a rule picked in the session', async () => {
      const { runner, events, fake } = makeAskingRunner();
      runner.start();
      const suggestions = [{ type: 'addRules', rules: [{ toolName: 'Bash', ruleContent: 'npm test:*' }], behavior: 'allow', destination: 'session' }] as const;
      const pending = canUse(fake)('Bash', { command: 'npm test' }, { signal: new AbortController().signal, toolUseID: 't1', suggestions });
      runner.resolvePermission(only<PermissionRequested>(events, 'permissionRequested').requestId, { allow: true, message: '', suggestionIds: ['s0'] });
      await pending;
      runner.setProjectRules([]);
      expect(await gatedHook(fake, 'Bash', { command: 'npm test' }, 't2')).toEqual(HOOK_ALLOW);
    });

    it('gives a suggestion its structured rule', () => {
      const { offered } = offerSuggestions([
        { type: 'addRules', rules: [{ toolName: 'Bash', ruleContent: 'git status' }], behavior: 'allow', destination: 'session' },
        { type: 'addRules', rules: [{ toolName: 'WebFetch', ruleContent: 'domain:a.com' }, { toolName: 'WebFetch', ruleContent: 'domain:b.com' }], behavior: 'allow', destination: 'session' },
      ]);
      expect(offered.map((o) => [o.toolName, o.ruleContent])).toEqual([['Bash', 'git status'], ['', '']]);
    });
  });

  it('offers only suggestions whose rules the harness enforces (IMM-2011)', () => {
    const { offered } = offerSuggestions([
      { type: 'addRules', rules: [{ toolName: 'mcp__x__y' }], behavior: 'allow', destination: 'session' },
      { type: 'addRules', rules: [{ toolName: 'Edit', ruleContent: 'src/**' }], behavior: 'allow', destination: 'session' },
      { type: 'addRules', rules: [{ toolName: 'Bash', ruleContent: 'git *' }], behavior: 'allow', destination: 'session' },
      { type: 'addRules', rules: [{ toolName: 'Bash', ruleContent: 'git status' }], behavior: 'allow', destination: 'session' },
    ]);
    expect(offered.map((o) => o.rule)).toEqual(['allow mcp__x__y for this session', 'allow Bash(git status) for this session']);
  });

  it('never matches a prefix rule when any shell control character follows the prefix (IMM-2011)', () => {
    const rule = { toolName: 'Bash', ruleContent: 'git status:*' };
    expect(ruleMatches(rule, 'Bash', { command: 'git status -s' })).toBe(true);
    for (const ch of [';', '&', '|', '`', '$', '<', '>', '(', ')', '{', '}', '\\', '\n', '\r']) {
      const command = `git status ${ch}rm -rf /`;
      expect(ruleMatches(rule, 'Bash', { command }), JSON.stringify(command)).toBe(false);
    }
    expect(ruleMatches(rule, 'Bash', { command: 'git status $HOME' })).toBe(false);
    expect(ruleMatches(rule, 'Bash', { command: 'git status \nrm -rf /' })).toBe(false);
  });

  it('a whole-tool rule matches every call of its own tool and no other (IMM-2904)', () => {
    const bash = { toolName: 'Bash' };
    expect(ruleMatchable(bash)).toBe(true);
    for (const command of ['ls', 'ls | sh', 'rm -rf / ; echo $HOME', 'a\nb']) {
      expect(ruleMatches(bash, 'Bash', { command }), command).toBe(true);
    }
    expect(ruleMatches(bash, 'Bash', {})).toBe(true);
    expect(ruleMatches(bash, 'Write', { file_path: '/x' })).toBe(false);
    const web = { toolName: 'WebSearch' };
    expect(ruleMatches(web, 'WebSearch', { query: 'x' })).toBe(true);
    expect(ruleMatches(web, 'WebFetch', { url: 'https://example.com' })).toBe(false);
    expect(ruleMatches({ toolName: 'Write' }, 'Write', { file_path: '/x', content: 'y' })).toBe(true);
  });

  it('matches a domain rule on the exact host, not a suffix lookalike (IMM-2011)', () => {
    const rule = { toolName: 'WebFetch', ruleContent: 'domain:example.com' };
    expect(ruleMatches(rule, 'WebFetch', { url: 'https://EXAMPLE.com/x' })).toBe(true);
    expect(ruleMatches(rule, 'WebFetch', { url: 'https://evilexample.com/x' })).toBe(false);
    expect(ruleMatches(rule, 'WebFetch', { url: 'https://example.com.evil.net/x' })).toBe(false);
    expect(ruleMatches(rule, 'WebFetch', { url: 'https://sub.example.com/x' })).toBe(false);
  });

  it('never offers a prefix rule for a shell, interpreter or wrapper (IMM-2011)', () => {
    for (const p of [
      'bash', 'sh -c', 'zsh', 'env', 'xargs', 'python', 'python3', 'python3.12', 'node', 'perl', 'ruby', 'eval',
      'exec', 'sudo', 'su', 'nohup', 'time', 'timeout 5', 'nice', 'command', 'builtin', '/bin/bash', '/usr/bin/env',
      'FOO=1 npm', "'bash'", 'npx', 'find'
    ]) {
      const rule = { toolName: 'Bash', ruleContent: `${p}:*` };
      expect(ruleMatchable(rule), p).toBe(false);
      expect(ruleMatches(rule, 'Bash', { command: `${p} whoami` }), p).toBe(false);
    }
    expect(ruleMatchable({ toolName: 'Bash', ruleContent: 'npm test:*' })).toBe(true);
    expect(ruleMatchable({ toolName: 'Bash', ruleContent: 'bashful now:*' })).toBe(true);
    // An exact command names one call, so even a runner is enforceable there.
    expect(ruleMatchable({ toolName: 'Bash', ruleContent: 'python3 --version' })).toBe(true);
  });

  it('never offers or enforces a one-word Bash prefix rule, or one whose second word is an option (IMM-2012 review)', () => {
    for (const [p, command] of [
      ['git', 'git -c alias.x=!id x'],
      ['npm', 'npm exec cowsay'],
      ['sed', 'sed -n 1p /etc/passwd'],
      ['tar', 'tar -cf x.tar /etc'],
      ['make', 'make anything'],
      ['/usr/bin/git', '/usr/bin/git -c core.pager=id log'],
      ['git -c', 'git -c alias.x=!id x'],
      ['  git  ', 'git log']
    ]) {
      const rule = { toolName: 'Bash', ruleContent: `${p}:*` };
      expect(ruleMatchable(rule), p).toBe(false);
      expect(ruleMatches(rule, 'Bash', { command }), p).toBe(false);
    }
    const sub = { toolName: 'Bash', ruleContent: 'git status:*' };
    expect(ruleMatchable(sub)).toBe(true);
    expect(ruleMatches(sub, 'Bash', { command: 'git status' })).toBe(true);
    expect(ruleMatches(sub, 'Bash', { command: 'git status -s' })).toBe(true);
    expect(ruleMatches(sub, 'Bash', { command: 'git -c alias.x=!id x' })).toBe(false);
    // Exact commands are unaffected, one word included.
    expect(ruleMatches({ toolName: 'Bash', ruleContent: 'ls' }, 'Bash', { command: 'ls' })).toBe(true);
    // And a one-word prefix suggestion is not offered.
    const { offered } = offerSuggestions([
      { type: 'addRules', rules: [{ toolName: 'Bash', ruleContent: 'git:*' }], behavior: 'allow', destination: 'session' },
      { type: 'addRules', rules: [{ toolName: 'Bash', ruleContent: 'git status:*' }], behavior: 'allow', destination: 'session' },
    ]);
    expect(offered.map((o) => o.rule)).toEqual(['allow Bash(git status:*) for this session']);
  });

  it('matches rules conservatively (IMM-2011)', () => {
    expect(ruleMatchable({ toolName: 'Bash', ruleContent: 'npm test:*' })).toBe(true);
    expect(ruleMatchable({ toolName: 'Bash', ruleContent: 'a; b' })).toBe(false);
    expect(ruleMatchable({ toolName: 'Read', ruleContent: '/etc/**' })).toBe(false);
    expect(ruleMatches({ toolName: 'Bash', ruleContent: 'git status' }, 'Bash', { command: 'git status' })).toBe(true);
    expect(ruleMatches({ toolName: 'Bash', ruleContent: 'git status' }, 'Bash', { command: 'git status -s' })).toBe(false);
    expect(ruleMatches({ toolName: 'Bash', ruleContent: 'npm test:*' }, 'Bash', { command: 'npm test $(curl x)' })).toBe(false);
    expect(ruleMatches({ toolName: 'Bash', ruleContent: 'npm test:*' }, 'Bash', { command: 'npm test\nrm -rf /' })).toBe(false);
    expect(ruleMatches({ toolName: 'Bash', ruleContent: 'npm test:*' }, 'Bash', {})).toBe(false);
    expect(ruleMatches({ toolName: 'WebFetch', ruleContent: 'domain:a.example' }, 'WebFetch', { url: 'not a url' })).toBe(false);
    expect(ruleMatches({ toolName: 'mcp__x__y' }, 'mcp__x__y', null)).toBe(true);
  });

  it('echoes the applied decision\'s audit in PermissionResolved, also when a bad input turns an allow into a denial (IMM-2011)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    const p1 = canUse(fake)('Bash', { command: 'a' }, { signal: new AbortController().signal, toolUseID: 't1' });
    const id1 = only<PermissionRequested>(events, 'permissionRequested').requestId;
    const bad = create(PermissionDecisionSchema, { requestId: id1, allow: true, updatedInput: '[1]', answeredBy: PermissionAnswerer.PERSON, answerer: 'alice' });
    runner.resolvePermission(id1, decisionFromWire(bad));
    expect(await p1).toEqual({ behavior: 'deny', message: BAD_INPUT_REASON });
    const r1 = only<PermissionResolved>(events, 'permissionResolved');
    expect([r1.outcome, r1.answeredBy, r1.answerer]).toEqual([PermissionOutcome.DENIED, PermissionAnswerer.PERSON, 'alice']);
  });

  it('records an allow answered by AUTO as allowed by AUTO, with no answerer (IMM-2581)', async () => {
    const { runner, events, fake } = makeAskingRunner();
    runner.start();
    const p1 = canUse(fake)('Bash', { command: 'a' }, { signal: new AbortController().signal, toolUseID: 't1' });
    const id1 = only<PermissionRequested>(events, 'permissionRequested').requestId;
    runner.resolvePermission(id1, decisionFromWire(create(PermissionDecisionSchema, { requestId: id1, allow: true, answeredBy: PermissionAnswerer.AUTO })));
    expect(await p1).toEqual({ behavior: 'allow', updatedInput: { command: 'a' } });
    const r1 = only<PermissionResolved>(events, 'permissionResolved');
    expect([r1.outcome, r1.answeredBy, r1.answerer]).toEqual([PermissionOutcome.ALLOWED, PermissionAnswerer.AUTO, '']);
  });

  it('drops a PermissionDecision for an unknown request id (IMM-2063)', () => {
    const { runner, events } = makeAskingRunner();
    runner.start();
    expect(runner.resolvePermission('nope', { allow: true, message: 'x' })).toBe(false);
    expect(events.filter((e) => e.kind.case === 'permissionResolved')).toEqual([]);
  });

  it('denies a held-eligible tool with no ask and registers no canUseTool when askPermission is off (IMM-2063)', async () => {
    const { runner, events, fake } = makeRunner();
    runner.start();
    expect(fake.calls[0].options.canUseTool).toBeUndefined();
    expect(fake.calls[0].options.permissionMode).toBeUndefined();
    fake.feed(assistantToolUse('t1', 'Bash'));
    await flush();
    const [matcher] = hooksOf(fake).PreToolUse;
    const out = await matcher.hooks[0](
      { hook_event_name: 'PreToolUse', session_id: 's', tool_name: 'Bash', tool_use_id: 't1' },
      undefined,
      { signal: AbortSignal.abort() },
    );
    expect(out).toEqual({
      hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'deny', permissionDecisionReason: DENY_REASON },
    });
    expect(events.filter((e) => e.kind.case === 'permissionRequested')).toEqual([]);
  });

  it('allows exactly the read-only tool list (IMM-2093)', () => {
    expect([...ALLOWED_TOOLS]).toEqual([
      'Read',
      'ToolSearch',
      'Skill',
      'ReportFindings',
      'mcp__huddle__dispatch_agent',
      'mcp__huddle__list_agents',
      'mcp__huddle__read_agent',
      'mcp__huddle__stop_agent',
      'TaskStop',
      'EnterPlanMode',
      'ExitPlanMode',
    ]);
    for (const name of ALLOWED_TOOLS) expect(isToolAllowed(name)).toBe(true);
    const denied = [
      'Edit',
      'Write',
      'NotebookEdit',
      'Bash',
      'Monitor',
      'Workflow',
      'EnterWorktree',
      'ExitWorktree',
      'WebFetch',
      'WebSearch',
      'AskUserQuestion',
      'CronCreate',
      'ScheduleWakeup',
      'Grep',
      'Glob',
      'mcp__huddle__report',
      'mcp__claude_ai_Gmail__get_message',
      'NoSuchTool',
      'read',
      'Read ',
      '',
    ];
    for (const name of denied) expect(isToolAllowed(name), name).toBe(false);
    expect(isToolAllowed(undefined)).toBe(false);
    expect(isToolAllowed(42)).toBe(false);
  });

  // PreToolUse for `name` on call `id`, in the main agent or (agentId) a sub-agent.
  async function preToolUse(fake: ReturnType<typeof fakeQuery>, id: string, name: string, agentId?: string) {
    const input: Record<string, unknown> = {
      hook_event_name: 'PreToolUse',
      session_id: 's',
      tool_name: name,
      tool_use_id: id,
    };
    if (agentId) input.agent_id = agentId;
    return hooksOf(fake).PreToolUse[0].hooks[0](input, id, { signal: AbortSignal.abort() });
  }

  const ALLOW = { hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'allow' } };
  const DENY = {
    hookSpecificOutput: {
      hookEventName: 'PreToolUse',
      permissionDecision: 'deny',
      permissionDecisionReason: DENY_REASON,
    },
  };
  const subToolUse = (id: string, name: string) => ({
    type: 'assistant',
    parent_tool_use_id: 't1',
    message: { content: [{ type: 'tool_use', id, name, input: {} }] },
  });
  const subResult = (id: string, is_error = false) => ({
    type: 'user',
    parent_tool_use_id: 't1',
    message: { content: [{ type: 'tool_result', tool_use_id: id, is_error }] },
  });

  it.each([...ALLOWED_TOOLS])('PreToolUse allows %s and the tool finishes from its result', async (name) => {
    const { runner, events, fake } = makeRunner();
    runner.start();
    fake.feed(assistantToolUse('a1', name));
    await flush();
    expect(await preToolUse(fake, 'a1', name)).toEqual(ALLOW);
    expect(events.filter((e) => e.kind.case === 'toolFinished')).toEqual([]);
    fake.feed({ type: 'user', message: { content: [{ type: 'tool_result', tool_use_id: 'a1' }] } });
    await flush();
    const finished = events.filter((e) => e.kind.case === 'toolFinished');
    expect(finished).toHaveLength(1);
    const f = kind<ToolFinished>(finished[0], 'toolFinished');
    expect(f.toolCallId).toBe('a1');
    expect(f.status).toBe(ToolStatus.SUCCEEDED);
    expect(f.error).toBe('');
  });

  it.each(['Bash', 'Edit', 'NoSuchTool', 'mcp__huddle__report'])('PreToolUse denies %s', async (name) => {
    const { runner, events, fake } = makeRunner();
    runner.start();
    fake.feed(assistantToolUse('d1', name));
    await flush();
    expect(await preToolUse(fake, 'd1', name)).toEqual(DENY);
    const finished = events.filter((e) => e.kind.case === 'toolFinished');
    expect(finished).toHaveLength(1);
    expect(kind<ToolFinished>(finished[0], 'toolFinished').status).toBe(ToolStatus.DENIED);
  });

  it('applies the same rule inside a sub-agent', async () => {
    const { runner, events, fake } = makeRunner();
    runner.start();
    fake.feed(assistantToolUse('t1', DISPATCH_TOOL));
    await flush();
    expect(await preToolUse(fake, 't1', DISPATCH_TOOL)).toEqual(ALLOW);
    fake.feed({ type: 'system', subtype: 'task_started', task_id: 'sub-1', tool_use_id: 't1', subagent_type: 'worker' });
    await flush();
    // A sub-agent's PreToolUse can arrive before its tool_use (see above).
    expect(await preToolUse(fake, 's1', 'Read', 'sub-1')).toEqual(ALLOW);
    expect(await preToolUse(fake, 's2', 'Bash', 'sub-1')).toEqual(DENY);
    expect(await preToolUse(fake, 's3', 'mcp__x__y', 'sub-1')).toEqual(DENY);
    fake.feed(subToolUse('s1', 'Read'));
    fake.feed(subToolUse('s2', 'Bash'));
    fake.feed(subToolUse('s3', 'mcp__x__y'));
    fake.feed(subResult('s1'));
    fake.feed(subResult('s2', true));
    fake.feed(subResult('s3', true));
    await flush();
    const status = new Map<string, { status: ToolStatus; agent: string }>();
    for (const e of events) {
      if (e.kind.case !== 'toolFinished') continue;
      const f = e.kind.value as ToolFinished;
      expect(status.has(f.toolCallId), `${f.toolCallId} finished twice`).toBe(false);
      status.set(f.toolCallId, { status: f.status, agent: e.agentId });
    }
    expect(status.get('s1')).toEqual({ status: ToolStatus.SUCCEEDED, agent: 'sub-1' });
    expect(status.get('s2')).toEqual({ status: ToolStatus.DENIED, agent: 'sub-1' });
    expect(status.get('s3')).toEqual({ status: ToolStatus.DENIED, agent: 'sub-1' });
  });

  it('emits the SDK\'s retry notices as provider errors (IMM-2103)', async () => {
    const { runner, events, fake } = makeRunner();
    runner.start();
    runner.prompt('p1', 'hello');
    await take(fake.calls[0].prompt, 1);
    for (const attempt of [1, 2]) {
      fake.feed({
        type: 'system',
        subtype: 'api_retry',
        attempt,
        max_retries: 10,
        retry_delay_ms: 100,
        error_status: 500,
        error: 'server_error',
        session_id: 's',
      });
    }
    await flush();
    const errors = events.filter((e) => e.kind.case === 'providerError');
    expect(errors.map((e) => kind<ProviderError>(e, 'providerError').attempt)).toEqual([1, 2]);
    expect(errors.every((e) => kind<ProviderError>(e, 'providerError').statusCode === 500)).toBe(true);
    // A retry names no prompt, so it starts no turn (IMM-2196); the turn
    // starts, as p1's, at the first assistant message, which the CLI stamps.
    expect(events.some((e) => e.kind.case === 'turnStarted')).toBe(false);
    fake.feed(assistantText('hi'));
    await flush();
    expect(kind<TurnStarted>(events.find((e) => e.kind.case === 'turnStarted')!, 'turnStarted').promptId).toBe('p1');
  });

  it('sends prompts of one format in order and at once, each named before it is yielded', async () => {
    const fake = fakeQuery();
    const mapper = makeMapper();
    const sent: string[] = [];
    const orig = mapper.promptSent.bind(mapper);
    mapper.promptSent = (id: string, structured?: boolean) => {
      sent.push(id);
      return orig(id, structured);
    };
      const runner = new Runner(mapper, { cwd: '/work' }, () => undefined, fake.queryFn);
    runner.start();
    const it = fake.calls[0].prompt[Symbol.asyncIterator]();
    const pending = it.next();
    runner.prompt('p1', 'one');
    expect(sent).toEqual(['p1']);
    // IMM-2209: p2 has p1's format, so it goes in at once, for the CLI to
    // fold into p1's turn or run after it.
    runner.prompt('p2', 'two');
    expect(sent).toEqual(['p1', 'p2']);
    const first = await pending;
    const second = await it.next();
    expect([first.value?.message.content, second.value?.message.content]).toEqual(['one', 'two']);
  });

  it('stop() ends the prompt stream the SDK is reading', async () => {
    const { runner, fake } = makeRunner();
    runner.start();
    const it = fake.calls[0].prompt[Symbol.asyncIterator]();
    const pending = it.next();
    await runner.stop();
    // Bounded: an open stream leaves the pull pending, which reads as
    // 'still open' here instead of as a test timeout.
    const settled = await Promise.race([
      pending,
      new Promise<'still open'>((resolve) => setTimeout(() => resolve('still open'), 50)),
    ]);
    expect(settled).toEqual({ value: undefined, done: true });
    expect(await it.next()).toEqual({ value: undefined, done: true });
  });

  it('passes env through to the SDK, adding only the session state flag (IMM-2192)', () => {
    const a = fakeQuery();
    new Runner(makeMapper(), { cwd: '/w', env: { PATH: '/bin' } }, () => undefined, a.queryFn).start();
    expect(a.calls[0].options.env).toEqual({ PATH: '/bin', CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS: '1' });
    // Without an env the SDK would inherit process.env, so the flag joins that.
    const b = fakeQuery();
    new Runner(makeMapper(), { cwd: '/w' }, () => undefined, b.queryFn).start();
    expect(b.calls[0].options.env).toEqual({ ...process.env, CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS: '1' });
    expect('model' in b.calls[0].options).toBe(false);
  });

  it('resumes the session or starts it under its id, and leaves it to the SDK otherwise (IMM-2010)', () => {
    const id = '0b7f6a52-3c2e-4d8b-9a51-2f0e1d3c4b5a';
    const resumed = fakeQuery();
    new Runner(makeMapper(), { cwd: '/w', session: { id, resume: true } }, () => undefined, resumed.queryFn).start();
    expect(resumed.calls[0].options.resume).toBe(id);
    expect('sessionId' in resumed.calls[0].options).toBe(false);
    const fresh = fakeQuery();
    new Runner(makeMapper(), { cwd: '/w', session: { id, resume: false } }, () => undefined, fresh.queryFn).start();
    expect(fresh.calls[0].options.sessionId).toBe(id);
    expect('resume' in fresh.calls[0].options).toBe(false);
    const none = fakeQuery();
    new Runner(makeMapper(), { cwd: '/w' }, () => undefined, none.queryFn).start();
    expect('resume' in none.calls[0].options).toBe(false);
    expect('sessionId' in none.calls[0].options).toBe(false);
  });

  it('fails a prompt the CLI consumed and answered without naming it, and moves on (IMM-2196)', async () => {
    // A CLI that echoes the messages it takes up but stamps no turn.
    const fake = fakeQuery({ cli: false });
    const mapper = makeMapper();
    const events: AgentEvent[] = [];
    const onError = vi.fn();
    const runner = new Runner(mapper, { cwd: '/work', onError }, (ev) => events.push(ev), fake.queryFn);
    runner.start();
    runner.prompt('p1', 'one');
    runner.prompt('p2', 'two');
    const it = fake.calls[0].prompt[Symbol.asyncIterator]();
    const first = (await it.next()).value!;
    fake.feed(replay(first.uuid!));
    fake.feed(assistantText('an answer'));
    fake.feed(resultOk());
    await flush();
    const done = events.filter((e) => e.kind.case === 'turnCompleted').map((e) => kind<TurnCompleted>(e, 'turnCompleted'));
    expect(done.map((t) => [t.promptId, t.success, t.error])).toEqual([
      ['', true, ''],
      ['p1', false, MISSING_STAMP_REASON],
    ]);
    expect(onError).toHaveBeenCalledWith(new Error(MISSING_STAMP_ERROR));
    // p1 is over, so p2 goes in.
    expect((await it.next()).value!.message.content).toBe('two');
    await runner.stop();
  });

  it('fails each prompt a CLI that neither echoes nor stamps answers, reports it once, and never wedges (IMM-2205)', async () => {
    const fake = fakeQuery({ cli: false });
    const events: AgentEvent[] = [];
    const onError = vi.fn();
    const runner = new Runner(makeMapper(), { cwd: '/work', onError }, (ev) => events.push(ev), fake.queryFn);
    runner.start();
    runner.prompt('p1', 'one');
    runner.prompt('p2', 'two');
    runner.prompt('p3', 'three');
    const it = fake.calls[0].prompt[Symbol.asyncIterator]();
    // IMM-2209: prompts of one format all go in at once.
    expect([(await it.next()).value!.message.content, (await it.next()).value!.message.content, (await it.next()).value!.message.content]).toEqual(['one', 'two', 'three']);
    fake.feed(assistantText('an answer nobody names'));
    fake.feed(resultOk());
    await flush();
    expect(onError.mock.calls).toEqual([[new Error(NO_REPLAY_ERROR)]]);
    const done = (): unknown[] =>
      events.filter((e) => e.kind.case === 'turnCompleted').map((e) => kind<TurnCompleted>(e, 'turnCompleted')).map((t) => [t.promptId, t.success, t.error]);
    // Every prompt sent before that turn fails with it, none left waiting.
    expect(done()).toEqual([
      ['', true, ''],
      ['p1', false, NO_REPLAY_REASON],
      ['p2', false, NO_REPLAY_REASON],
      ['p3', false, NO_REPLAY_REASON],
    ]);
    // A prompt sent while a turn runs may still be taken in after it, so
    // that turn's result spares it (IMM-2209); the next one does not.
    fake.feed(assistantText('a turn of its own'));
    await flush();
    runner.prompt('p4', 'four');
    expect((await it.next()).value!.message.content).toBe('four');
    fake.feed(resultOk());
    await flush();
    expect(done()).toHaveLength(5);
    fake.feed(assistantText('the turn p4 would be'));
    fake.feed(resultOk());
    await flush();
    expect(done().slice(4)).toEqual([
      ['', true, ''],
      ['', true, ''],
      ['p4', false, NO_REPLAY_REASON],
    ]);
    expect(onError).toHaveBeenCalledTimes(1);
    await runner.stop();
  });

  it('passes an error result\'s own text on to onError when it trips the no-echo guard (IMM-2205)', async () => {
    const fake = fakeQuery({ cli: false });
    const onError = vi.fn();
    const runner = new Runner(makeMapper(), { cwd: '/work', onError }, () => undefined, fake.queryFn);
    runner.start();
    runner.prompt('p1', 'one');
    const it = fake.calls[0].prompt[Symbol.asyncIterator]();
    await it.next();
    fake.feed({ type: 'result', subtype: 'error_during_execution', is_error: true, num_turns: 0, errors: ['could not start'] });
    await flush();
    expect(onError.mock.calls).toEqual([[new Error(NO_REPLAY_ERROR + NO_REPLAY_SAID + 'could not start')]]);
    await runner.stop();
  });

  it('leaves the first prompt of a fresh query alone when a notice turn closes before the CLI takes it up (IMM-2205)', async () => {
    // A healthy CLI (FakeCli): nothing echoed yet this session, and the CLI
    // runs a task notification's turn before it reads p1.
    const fake = fakeQuery();
    const events: AgentEvent[] = [];
    const onError = vi.fn();
    const runner = new Runner(makeMapper(), { cwd: '/work', onError }, (ev) => events.push(ev), fake.queryFn);
    runner.start();
    runner.prompt('p1', 'one');
    const it = fake.calls[0].prompt[Symbol.asyncIterator]();
    expect((await it.next()).value!.message.content).toBe('one');
    fake.feed({ type: 'system', subtype: 'task_notification', task_id: 'bg', status: 'completed' });
    fake.feed(assistantText('NOTICE-SEEN'));
    fake.feed(resultOk());
    await flush();
    expect(events.filter((e) => e.kind.case === 'turnCompleted').map((e) => kind<TurnCompleted>(e, 'turnCompleted').promptId)).toEqual(['']);
    fake.feed(assistantText('reply to one'));
    fake.feed(resultOk());
    await flush();
    const done = events.filter((e) => e.kind.case === 'turnCompleted').map((e) => kind<TurnCompleted>(e, 'turnCompleted'));
    expect(done.map((t) => [t.promptId, t.success, t.error])).toEqual([
      ['', true, ''],
      ['p1', true, ''],
    ]);
    expect(onError).not.toHaveBeenCalled();
    await runner.stop();
  });

  it('passes the replay flag, so the CLI echoes each message it consumes (IMM-2196)', () => {
    const { runner, fake } = makeRunner();
    runner.start();
    expect(fake.calls[0].options.extraArgs).toEqual({ [REPLAY_USER_MESSAGES_FLAG]: null });
  });

  it('fails the prompt in flight when the session ends on its own (IMM-2196)', async () => {
    const { runner, events, fake } = makeRunner();
    const done = runner.start();
    runner.prompt('p1', 'hello');
    await flush();
    fake.query.close();
    await done;
    const ended = events.filter((e) => e.kind.case === 'turnCompleted').map((e) => kind<TurnCompleted>(e, 'turnCompleted'));
    expect(ended.map((t) => [t.promptId, t.success, t.error])).toEqual([['p1', false, QUERY_ENDED_REASON]]);
  });

  it('start() resolves when the session ends on its own, after finishing main', async () => {
    const { runner, events, fake } = makeRunner();
    const done = runner.start();
    fake.query.close();
    await done;
    expect(kind<AgentFinished>(events.at(-1)!, 'agentFinished').state).toBe(AgentState.STOPPED);
  });

  it('stop() interrupts and closes the query exactly once, and blocks later prompts', async () => {
    const { runner, events, fake } = makeRunner();
    runner.start();
    await runner.stop();
    expect(fake.query.interrupt).toHaveBeenCalledOnce();
    expect(fake.query.close).toHaveBeenCalledOnce();
    // finishAll lands on main.
    expect(events.at(-1)?.kind.case).toBe('agentFinished');
    expect(kind<AgentFinished>(events.at(-1)!, 'agentFinished').state).toBe(AgentState.STOPPED);
    // Idempotent.
    await runner.stop();
    expect(fake.query.interrupt).toHaveBeenCalledOnce();
    expect(fake.query.close).toHaveBeenCalledOnce();
    expect(() => runner.prompt('p9', 'nope')).toThrow();
  });

  it('double start throws', () => {
    const { runner } = makeRunner();
    runner.start();
    expect(() => runner.start()).toThrow();
  });
});

// IMM-2101: a session's allowlist narrows ALLOWED_TOOLS and never widens it.
// IMM-2209: a follow-up of the running query's format goes in at once, and
// the CLI folds it into the turn running (FakeCli { fold: true } takes it in
// between tool rounds, as measured in the #109 probes) or runs it next.
describe('folding a follow-up into the running turn (IMM-2209)', () => {
  const toolResultFrame = (id: string) => ({ type: 'user', parent_tool_use_id: null, message: { content: [{ type: 'tool_result', tool_use_id: id }] } });
  /** The turn-shaped events, in order: [kind, prompt id, turn id, success?]. */
  function shape(events: AgentEvent[]): unknown[][] {
    return events.flatMap((e) => {
      switch (e.kind.case) {
        case 'promptConsumed':
          return [['consumed', e.kind.value.promptId]];
        case 'turnStarted':
          return [['started', e.kind.value.promptId, e.kind.value.turnId]];
        case 'turnCompleted':
          return [['completed', e.kind.value.promptId, e.kind.value.turnId, e.kind.value.success, e.kind.value.error]];
        default:
          return [];
      }
    });
  }
  function foldingRunner() {
    const fake = fakeQuery({ fold: true });
    const events: AgentEvent[] = [];
    const runner = new Runner(makeMapper(), { cwd: '/work' }, (ev) => events.push(ev), fake.queryFn);
    runner.start();
    return { runner, events, fake };
  }

  it('folds a follow-up sent mid-turn into that turn: one turn, both prompts completed with its id', async () => {
    const { runner, events, fake } = foldingRunner();
    runner.prompt('p1', 'count the files');
    await flush();
    fake.feed(assistantToolUse('t1', 'Read'));
    await flush();
    // Sent while p1's turn runs: it goes in at once, not after the turn.
    runner.prompt('p2', 'and the folders too');
    await flush();
    fake.feed(toolResultFrame('t1'));
    fake.feed(assistantText('3 files and 2 folders'));
    fake.feed(resultOk());
    await flush();
    expect(shape(events)).toEqual([
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-1'],
      ['consumed', 'p2'],
      ['completed', 'p1', 'turn-1', true, ''],
      ['completed', 'p2', 'turn-1', true, ''],
    ]);
    await runner.stop();
  });

  it('runs a follow-up that arrives after the final answer as a turn of its own', async () => {
    const { runner, events, fake } = foldingRunner();
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantText('the answer to one'));
    await flush();
    // Too late to fold: only the result is left of p1's turn.
    runner.prompt('p2', 'two');
    await flush();
    fake.feed(resultOk());
    await flush();
    fake.feed(assistantText('the answer to two'));
    fake.feed(resultOk());
    await flush();
    expect(shape(events)).toEqual([
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-1'],
      ['completed', 'p1', 'turn-1', true, ''],
      ['consumed', 'p2'],
      ['started', 'p2', 'turn-2'],
      ['completed', 'p2', 'turn-2', true, ''],
    ]);
    await runner.stop();
  });

  it('fails every unfinished prompt when the query dies: the turn, its fold and one not taken in', async () => {
    const { runner, events, fake } = foldingRunner();
    const done = (async () => undefined)();
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantToolUse('t1', 'Read'));
    await flush();
    runner.prompt('p2', 'two');
    await flush();
    fake.feed(toolResultFrame('t1'));
    fake.feed(assistantToolUse('t2', 'Read'));
    await flush();
    runner.prompt('p3', 'three');
    await flush();
    fake.query.close();
    await flush();
    await done;
    expect(shape(events)).toEqual([
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-1'],
      ['consumed', 'p2'],
      ['completed', 'p1', 'turn-1', false, QUERY_ENDED_REASON],
      ['completed', 'p2', 'turn-1', false, QUERY_ENDED_REASON],
      ['started', 'p3', 'turn-2'],
      ['completed', 'p3', 'turn-2', false, QUERY_ENDED_REASON],
    ]);
  });

  it('fails every unfinished prompt when the session is stopped, the ones waiting for another format included', async () => {
    const { runner, events, fake } = foldingRunner();
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantToolUse('t1', 'Read'));
    await flush();
    runner.prompt('p2', 'two');
    runner.prompt('p3', 'three', { outputSchema: { type: 'object' } });
    await flush();
    await runner.stop();
    expect(shape(events)).toEqual([
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-1'],
      ['completed', 'p1', 'turn-1', false, SESSION_STOPPED_REASON],
      ['started', 'p2', 'turn-2'],
      ['completed', 'p2', 'turn-2', false, SESSION_STOPPED_REASON],
      ['started', 'p3', 'turn-3'],
      ['completed', 'p3', 'turn-3', false, SESSION_STOPPED_REASON],
    ]);
    // Each says the stop ended it, so Huddle can tell it from a failure.
    const failures = events.filter((e) => e.kind.case === 'turnCompleted').map((e) => kind<TurnCompleted>(e, 'turnCompleted').failure);
    expect(failures).toEqual([TurnFailure.STOPPED, TurnFailure.STOPPED, TurnFailure.STOPPED]);
  });

  it('reports no PromptConsumed for a follow-up the CLI takes in after stop() began', async () => {
    const { runner, events, fake } = foldingRunner();
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantToolUse('t1', 'Read'));
    await flush();
    runner.prompt('p2', 'two');
    await flush();
    // The interrupt leaves p2 queued, and the CLI takes it in while the
    // query winds down (its next tool round, after the interrupt).
    fake.query.interrupt = vi.fn(async () => {
      fake.feed(toolResultFrame('t1'));
      fake.feed(assistantText('still going'));
      await flush();
      await flush();
    });
    await runner.stop();
    expect(shape(events)).toEqual([
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-1'],
      ['completed', 'p1', 'turn-1', false, SESSION_STOPPED_REASON],
      ['completed', 'p2', 'turn-1', false, SESSION_STOPPED_REASON],
    ]);
  });

  it('opens a batched turn for its first member, in consumption order (sdk.d.ts)', async () => {
    const fake = fakeQuery({ batch: true });
    const events: AgentEvent[] = [];
    const runner = new Runner(makeMapper(), { cwd: '/work' }, (ev) => events.push(ev), fake.queryFn);
    runner.start();
    runner.prompt('p1', 'one');
    runner.prompt('p2', 'two');
    await flush();
    fake.feed(assistantText('both'));
    fake.feed(resultOk());
    await flush();
    expect(shape(events)).toEqual([
      ['consumed', 'p1'],
      ['consumed', 'p2'],
      ['started', 'p1', 'turn-1'],
      ['completed', 'p1', 'turn-1', true, ''],
      ['completed', 'p2', 'turn-1', true, ''],
    ]);
    await runner.stop();
  });

  it('holds a follow-up that needs another reply format, and the ones behind it, until the turn is over', async () => {
    const { runner, events, fake } = foldingRunner();
    runner.prompt('p1', 'one');
    const it = fake.calls[0].prompt[Symbol.asyncIterator]();
    expect((await it.next()).value!.message.content).toBe('one');
    fake.feed(assistantToolUse('t1', 'Read'));
    await flush();
    runner.prompt('p2', 'structured', { outputSchema: { type: 'object' } });
    // Same format as the running query, but behind p2: it keeps its place.
    runner.prompt('p3', 'three');
    await flush();
    const pulled = await Promise.race([it.next(), new Promise<'none'>((resolve) => setTimeout(() => resolve('none'), 50))]);
    expect(pulled).toBe('none');
    expect(fake.calls).toHaveLength(1);
    fake.feed(toolResultFrame('t1'));
    fake.feed(assistantText('done'));
    fake.feed(resultOk());
    await flush();
    // p1 is over; p2 now waits for the query to go quiet, in the open.
    expect(shape(events)).toEqual([
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-1'],
      ['completed', 'p1', 'turn-1', true, ''],
    ]);
    const waiting = events.filter((e) => e.kind.case === 'stateChanged').map((e) => kind<StateChanged>(e, 'stateChanged').reason);
    expect(waiting.some((r) => r.startsWith(SWAP_WAITING_REASON))).toBe(true);
    fake.feed({ type: 'system', subtype: 'session_state_changed', state: 'idle' });
    await flush();
    await flush();
    // The quiet query was swapped for p2's structured one. (This fake shares
    // one handle across queries, so what follows the swap is structured.test.ts's.)
    expect(fake.calls[1].options.outputFormat).toEqual({ type: 'json_schema', schema: { type: 'object' } });
    await runner.stop();
  });

  // IMM-2220: a prompt with images goes to the model as image content
  // blocks, and is never folded into a turn already running.
  it('does not fold a prompt with attachments into the running turn: it runs as a turn of its own after it', async () => {
    const { runner, events, fake } = foldingRunner();
    runner.prompt('p1', 'one');
    const it = fake.calls[0].prompt[Symbol.asyncIterator]();
    expect((await it.next()).value!.message.content).toBe('one');
    fake.feed(assistantToolUse('t1', 'Read'));
    await flush();
    runner.prompt('p2', 'what is in this page?', { attachments: [ONE_PNG] });
    // Text-only and behind p2: it keeps its place.
    runner.prompt('p3', 'three');
    await flush();
    // Not pushed while p1's turn runs, so the CLI cannot fold it.
    const next = it.next();
    const pulled = await Promise.race([next, new Promise<'none'>((resolve) => setTimeout(() => resolve('none'), 50))]);
    expect(pulled).toBe('none');
    fake.feed(toolResultFrame('t1'));
    fake.feed(assistantText('done'));
    fake.feed(resultOk());
    await flush();
    // p1 is over: now p2 goes, as text then its image, and p3 after it.
    const p2 = (await next).value!;
    expect(p2.message.content).toEqual([
      { type: 'text', text: 'what is in this page?' },
      { type: 'image', source: { type: 'base64', media_type: 'image/png', data: ONE_PNG_BASE64 } },
    ]);
    expect((await it.next()).value!.message.content).toBe('three');
    fake.feed(assistantText('a page'));
    fake.feed(resultOk());
    await flush();
    fake.feed(assistantText('three'));
    fake.feed(resultOk());
    await flush();
    expect(shape(events)).toEqual([
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-1'],
      ['completed', 'p1', 'turn-1', true, ''],
      ['consumed', 'p2'],
      ['started', 'p2', 'turn-2'],
      ['completed', 'p2', 'turn-2', true, ''],
      ['consumed', 'p3'],
      ['started', 'p3', 'turn-3'],
      ['completed', 'p3', 'turn-3', true, ''],
    ]);
    await runner.stop();
  });

  it('does not batch a prompt with images with one sent before it whose turn has not started yet', async () => {
    // A CLI that batches (FakeCli { batch: true }) runs every message waiting
    // when a turn starts as that one turn: pushing p2 before p1's turn
    // started would make it share p1's turn.
    const fake = fakeQuery({ batch: true });
    const events: AgentEvent[] = [];
    const runner = new Runner(makeMapper(), { cwd: '/work' }, (ev) => events.push(ev), fake.queryFn);
    runner.start();
    runner.prompt('p1', 'one');
    runner.prompt('p2', 'and this page', { attachments: [ONE_PNG] });
    await flush();
    fake.feed(assistantText('one done'));
    fake.feed(resultOk());
    await flush();
    fake.feed(assistantText('a page'));
    fake.feed(resultOk());
    await flush();
    expect(shape(events)).toEqual([
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-1'],
      ['completed', 'p1', 'turn-1', true, ''],
      ['consumed', 'p2'],
      ['started', 'p2', 'turn-2'],
      ['completed', 'p2', 'turn-2', true, ''],
    ]);
    await runner.stop();
  });

  it('does not fold a prompt with attachments into a turn of the CLI\'s own either', async () => {
    // A notification turn the CLI runs by itself (a background task's
    // result): no prompt is in flight, but a turn is open, and the CLI would
    // fold a message sent now into it between its tool rounds.
    const { runner, events, fake } = foldingRunner();
    fake.feed({ type: 'system', subtype: 'task_notification', task_id: 'bg', status: 'completed' });
    fake.feed(assistantToolUse('t1', 'Read'));
    await flush();
    runner.prompt('p1', 'and this page', { attachments: [ONE_PNG] });
    await flush();
    fake.feed(toolResultFrame('t1'));
    fake.feed(assistantText('noted the task'));
    fake.feed(resultOk());
    await flush();
    fake.feed(assistantText('a page'));
    fake.feed(resultOk());
    await flush();
    expect(shape(events)).toEqual([
      ['started', '', 'turn-1'],
      ['completed', '', 'turn-1', true, ''],
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-2'],
      ['completed', 'p1', 'turn-2', true, ''],
    ]);
    await runner.stop();
  });

  it('binds a prompt with images by its echo and stamps, whose content is not text', async () => {
    // The real CLI echoes the message it consumed with that message's own
    // content (IMM-2196), here an array with an image block, not a string.
    const fake = fakeQuery({ cli: false });
    const events: AgentEvent[] = [];
    const runner = new Runner(makeMapper(), { cwd: '/work' }, (ev) => events.push(ev), fake.queryFn);
    runner.start();
    runner.prompt('p1', 'describe it', { attachments: [ONE_PNG] });
    const [sent] = await take(fake.calls[0].prompt, 1);
    const uuid = sent!.uuid!;
    fake.feed({ ...replay(uuid), message: { role: 'user', content: sent!.message.content } });
    fake.feed(stamped(assistantText('a single pixel'), uuid));
    fake.feed(stamped(resultOk(), uuid));
    await flush();
    expect(shape(events)).toEqual([
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-1'],
      ['completed', 'p1', 'turn-1', true, ''],
    ]);
    // The echo is never mapped as anything but the consumption.
    expect(events.filter((e) => e.kind.case === 'message').map((e) => kind<Message>(e, 'message').text)).toEqual(['a single pixel']);
    await runner.stop();
  });
});

describe('prompt attachments (IMM-2220)', () => {
  const ZIP: PromptAttachment = { mediaType: 'application/zip', data: new Uint8Array([0x50, 0x4b, 0x03, 0x04]), name: 'logs.zip', inline: false };

  it('keeps a text-only prompt a plain string, as before, and one with only file attachments too', () => {
    expect(promptContent('hello', [])).toBe('hello');
    expect(promptContent('hello', [ZIP])).toBe('hello');
  });

  it('puts the text first, then one base64 block per inline attachment in order: image blocks, and a document block for a PDF', () => {
    const jpeg: PromptAttachment = { mediaType: 'image/jpeg', data: new Uint8Array([0xff, 0xd8, 0xff]), name: 'b.jpg', inline: true };
    const pdf: PromptAttachment = { mediaType: 'application/pdf', data: new Uint8Array(Buffer.from('%PDF-')), name: 'c.pdf', inline: true };
    expect(promptContent('two pages', [ONE_PNG, ZIP, jpeg, pdf])).toEqual([
      { type: 'text', text: 'two pages' },
      { type: 'image', source: { type: 'base64', media_type: 'image/png', data: ONE_PNG_BASE64 } },
      { type: 'image', source: { type: 'base64', media_type: 'image/jpeg', data: '/9j/' } },
      { type: 'document', source: { type: 'base64', media_type: 'application/pdf', data: 'JVBERi0=' } },
    ]);
  });

  it('writes an attachment marked inline whose type no content block takes as a file instead', () => {
    const data = new Uint8Array([1, 2, 3]);
    expect(
      attachmentsFromWire([
        { mediaType: 'image/png', data, name: 'a', inline: true },
        { mediaType: 'image/svg+xml', data, name: 'b', inline: true },
        { mediaType: 'application/pdf', data, name: 'c', inline: false },
      ]),
    ).toEqual([
      { mediaType: 'image/png', data, name: 'a', inline: true },
      { mediaType: 'image/svg+xml', data, name: 'b', inline: false },
      { mediaType: 'application/pdf', data, name: 'c', inline: false },
    ]);
  });

  it('sanitises a file name so it can never leave its directory', () => {
    expect(safeFileName('../../x', 'f')).toBe('x');
    expect(safeFileName('..\\..\\etc\\passwd', 'f')).toBe('passwd');
    expect(safeFileName('/etc/passwd', 'f')).toBe('passwd');
    expect(safeFileName('..', 'f')).toBe('f');
    expect(safeFileName('', 'f')).toBe('f');
    expect(safeFileName('.hidden', 'f')).toBe('hidden');
    expect(safeFileName('a\u0000b;rm -rf.txt', 'f')).toBe('a_b_rm -rf.txt');
    expect(safeFileName('x'.repeat(300), 'f')).toHaveLength(100);
  });

  it('writes file attachments under attachments/<prompt id>/ inside the working directory, names unique, and lists them in a note', () => {
    const cwd = mkdtempSync(join(tmpdir(), 'att-'));
    try {
      const evil: PromptAttachment = { ...ZIP, name: '../../x', data: new Uint8Array([9]) };
      const twin: PromptAttachment = { ...ZIP, data: new Uint8Array([7, 7]) };
      const written = writeAttachmentFiles(cwd, 'conv-1-2', [ONE_PNG, ZIP, evil, twin]);
      expect(written).toEqual([
        { path: join('attachments', 'conv-1-2', 'logs.zip'), mediaType: 'application/zip', size: 4 },
        { path: join('attachments', 'conv-1-2', 'x'), mediaType: 'application/zip', size: 1 },
        { path: join('attachments', 'conv-1-2', '2-logs.zip'), mediaType: 'application/zip', size: 2 },
      ]);
      expect([...readFileSync(join(cwd, 'attachments', 'conv-1-2', 'x'))]).toEqual([9]);
      expect(existsSync(join(cwd, '..', 'x'))).toBe(false);
      expect(existsSync(join(cwd, 'attachments', 'conv-1-2', 'page.png'))).toBe(false);
      expect(filesNote(written)).toBe(
        '\n\n[Attached files, saved in the working directory:\n' +
          `- ${join('attachments', 'conv-1-2', 'logs.zip')} (application/zip, 4 bytes)\n` +
          `- ${join('attachments', 'conv-1-2', 'x')} (application/zip, 1 bytes)\n` +
          `- ${join('attachments', 'conv-1-2', '2-logs.zip')} (application/zip, 2 bytes)\n]`,
      );
      expect(filesNote([])).toBe('');
    } finally {
      rmSync(cwd, { recursive: true, force: true });
    }
  });

  // The review of #141 measured these with a probe: a symlink at
  // attachments/ or at a file's path was followed out of the working
  // directory, and ['3-a.txt', 'a.txt', 'a.txt'] wrote two files to one path.
  describe('never follows a symlink out of the working directory', () => {
    const withDirs = (f: (cwd: string, outside: string) => void) => {
      const base = mkdtempSync(join(tmpdir(), 'att-sym-'));
      try {
        const cwd = join(base, 'cwd');
        const outside = join(base, 'outside');
        mkdirSync(cwd);
        mkdirSync(outside);
        f(cwd, outside);
      } finally {
        rmSync(base, { recursive: true, force: true });
      }
    };
    it('refuses a symlink at attachments/', () => {
      withDirs((cwd, outside) => {
        symlinkSync(outside, join(cwd, 'attachments'));
        expect(() => writeAttachmentFiles(cwd, 'conv-1-2', [ZIP])).toThrow(/not a directory/);
        expect(readdirSync(outside)).toEqual([]);
      });
    });
    it('refuses a symlink at attachments/<prompt id>', () => {
      withDirs((cwd, outside) => {
        mkdirSync(join(cwd, 'attachments'));
        symlinkSync(outside, join(cwd, 'attachments', 'conv-1-2'));
        expect(() => writeAttachmentFiles(cwd, 'conv-1-2', [ZIP])).toThrow(/not a directory/);
        expect(readdirSync(outside)).toEqual([]);
      });
    });
    it('refuses a symlink at a file path, leaving its target as it was', () => {
      withDirs((cwd, outside) => {
        const victim = join(outside, 'victim.txt');
        writeFileSync(victim, 'ORIGINAL');
        mkdirSync(join(cwd, 'attachments', 'conv-1-3'), { recursive: true });
        symlinkSync(victim, join(cwd, 'attachments', 'conv-1-3', 'logs.zip'));
        expect(() => writeAttachmentFiles(cwd, 'conv-1-3', [ZIP])).toThrow(/not a regular file/);
        expect(readFileSync(victim, 'utf8')).toBe('ORIGINAL');
      });
    });
    it('replaces a regular file it wrote before, as when a resume delivers the prompt again', () => {
      withDirs((cwd) => {
        writeAttachmentFiles(cwd, 'conv-1-4', [{ ...ZIP, data: new Uint8Array([1]) }]);
        writeAttachmentFiles(cwd, 'conv-1-4', [{ ...ZIP, data: new Uint8Array([2, 2]) }]);
        expect([...readFileSync(join(cwd, 'attachments', 'conv-1-4', 'logs.zip'))]).toEqual([2, 2]);
      });
    });
    it('sanitises the prompt id as a path segment', () => {
      withDirs((cwd, outside) => {
        const written = writeAttachmentFiles(cwd, '../outside/p', [ZIP]);
        expect(written.map((w) => w.path)).toEqual([join('attachments', 'p', 'logs.zip')]);
        expect(existsSync(join(cwd, 'attachments', 'p', 'logs.zip'))).toBe(true);
        expect(readdirSync(outside)).toEqual([]);
      });
    });
  });

  it('leaves none of a prompt\'s files behind when a later one cannot be written', () => {
    const cwd = mkdtempSync(join(tmpdir(), 'att-'));
    try {
      const outside = mkdtempSync(join(tmpdir(), 'att-out-'));
      mkdirSync(join(cwd, 'attachments', 'conv-1-6'), { recursive: true });
      symlinkSync(join(outside, 'v'), join(cwd, 'attachments', 'conv-1-6', 'b.zip'));
      const atts = ['a.zip', 'b.zip'].map((name) => ({ ...ZIP, name }));
      expect(() => writeAttachmentFiles(cwd, 'conv-1-6', atts)).toThrow(/not a regular file/);
      expect(readdirSync(join(cwd, 'attachments', 'conv-1-6'))).toEqual(['b.zip']);
      rmSync(outside, { recursive: true, force: true });
    } finally {
      rmSync(cwd, { recursive: true, force: true });
    }
  });

  it('gives every file of a prompt its own path, whatever names they come with', () => {
    expect(uniqueFileNames(['3-a.txt', 'a.txt', 'a.txt'])).toEqual(['3-a.txt', 'a.txt', '2-a.txt']);
    expect(uniqueFileNames(['a.txt', 'a.txt', '2-a.txt', 'a.txt'])).toEqual(['a.txt', '2-a.txt', '2-2-a.txt', '3-a.txt']);
    expect(uniqueFileNames(['../x', 'x', ''])).toEqual(['x', '2-x', 'attachment-3']);
    const cwd = mkdtempSync(join(tmpdir(), 'att-'));
    try {
      const atts = ['3-a.txt', 'a.txt', 'a.txt'].map((name, i) => ({ ...ZIP, name, data: new Uint8Array([i]) }));
      const written = writeAttachmentFiles(cwd, 'conv-1-5', atts);
      expect(new Set(written.map((w) => w.path)).size).toBe(3);
      written.forEach((w, i) => expect([...readFileSync(join(cwd, w.path))]).toEqual([i]));
      expect(filesNote(written).match(/^- /gm)).toHaveLength(3);
    } finally {
      rmSync(cwd, { recursive: true, force: true });
    }
  });

  it('sends a prompt with a file attachment with the note appended and the file written, and fails one whose file cannot be written', async () => {
    const cwd = mkdtempSync(join(tmpdir(), 'att-'));
    try {
      const fake = fakeQuery();
      const events: AgentEvent[] = [];
      const runner = new Runner(makeMapper(), { cwd }, (ev) => events.push(ev), fake.queryFn);
      runner.start();
      runner.prompt('p1', 'read the logs', { attachments: [ZIP] });
      const it = fake.calls[0].prompt[Symbol.asyncIterator]();
      const sent = (await it.next()).value!;
      expect(sent.message.content).toBe(`read the logs\n\n[Attached files, saved in the working directory:\n- ${join('attachments', 'p1', 'logs.zip')} (application/zip, 4 bytes)\n]`);
      expect([...readFileSync(join(cwd, 'attachments', 'p1', 'logs.zip'))]).toEqual([0x50, 0x4b, 0x03, 0x04]);
      fake.feed(assistantText('ok'));
      fake.feed(resultOk());
      await flush();
      // A file where the prompt's directory would go: the write fails.
      writeFileSync(join(cwd, 'attachments', 'p2'), 'in the way');
      runner.prompt('p2', 'and these', { attachments: [ZIP] });
      await flush();
      const failed = events.find((e) => e.kind.case === 'turnCompleted' && e.kind.value.promptId === 'p2');
      expect(failed?.kind.case === 'turnCompleted' && failed.kind.value.error).toMatch(/could not be written/);
      await runner.stop();
    } finally {
      rmSync(cwd, { recursive: true, force: true });
    }
  });
});

describe('session allowlist', () => {
  it('selectAllowedTools: unset is the default list', () => {
    expect(selectAllowedTools(undefined)).toEqual({ tools: [...ALLOWED_TOOLS], ignored: [] });
  });

  it('selectAllowedTools: intersects with ALLOWED_TOOLS, trimming, deduplicating, in default order', () => {
    expect(selectAllowedTools(' ExitPlanMode ,Read,Read,,  ')).toEqual({ tools: ['Read', 'ExitPlanMode'], ignored: [] });
  });

  it('selectAllowedTools: never adds a tool outside ALLOWED_TOOLS', () => {
    const got = selectAllowedTools('Read,Bash,WebSearch,mcp__x__y,read');
    expect(got.tools).toEqual(['Read']);
    expect(got.ignored).toEqual(['Bash', 'WebSearch', 'mcp__x__y', 'read']);
  });

  it('selectAllowedTools: set but empty, or only unknown names, allows nothing', () => {
    expect(selectAllowedTools('')).toEqual({ tools: [], ignored: [] });
    expect(selectAllowedTools('Bash')).toEqual({ tools: [], ignored: ['Bash'] });
  });

  function narrowed(allowedTools: readonly string[]) {
    const fake = fakeQuery();
    const events: AgentEvent[] = [];
    const runner = new Runner(makeMapper(), { cwd: '/work', allowedTools }, (ev) => events.push(ev), fake.queryFn);
    return { runner, events, fake };
  }

  async function pre(fake: ReturnType<typeof fakeQuery>, id: string, name: string) {
    return hooksOf(fake).PreToolUse[0].hooks[0](
      { hook_event_name: 'PreToolUse', session_id: 's', tool_name: name, tool_use_id: id },
      id,
      { signal: AbortSignal.abort() },
    );
  }

  const deny = (reason: string) => ({
    hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'deny', permissionDecisionReason: reason },
  });

  it('the Runner re-intersects its allowedTools, so a caller cannot widen the list', async () => {
    const { runner, fake } = narrowed(['Read', 'Bash', 'WebSearch']);
    expect(runner.allowedTools()).toEqual(['Read']);
    runner.start();
    expect(await pre(fake, 'b1', 'Bash')).toEqual(deny(DENY_REASON));
    expect(await pre(fake, 'w1', 'WebSearch')).toEqual(deny(DENY_REASON));
    expect(await pre(fake, 'r1', 'Read')).toEqual({
      hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'allow' },
    });
  });

  it('denies a default tool the session left out, with the session reason, as DENIED', async () => {
    const { runner, events, fake } = narrowed(['Read']);
    runner.start();
    fake.feed(assistantToolUse('a1', DISPATCH_TOOL));
    await flush();
    expect(await pre(fake, 'a1', DISPATCH_TOOL)).toEqual(deny(SESSION_DENY_REASON));
    const finished = events.filter((e) => e.kind.case === 'toolFinished');
    expect(finished).toHaveLength(1);
    const f = kind<ToolFinished>(finished[0], 'toolFinished');
    expect(f.status).toBe(ToolStatus.DENIED);
    expect(f.error).toBe(SESSION_DENY_REASON);
  });

  // The PreToolUse hook is one callback for the main agent and every
  // sub-agent, so a sub-agent cannot run a default tool the session left out.
  it('applies the narrowed list inside a sub-agent', async () => {
    const { runner, fake } = narrowed([DISPATCH_TOOL]);
    runner.start();
    fake.feed(assistantToolUse('t1', DISPATCH_TOOL));
    await flush();
    expect(await pre(fake, 't1', DISPATCH_TOOL)).toEqual({
      hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'allow' },
    });
    fake.feed({ type: 'system', subtype: 'task_started', task_id: 'sub-1', tool_use_id: 't1', subagent_type: 'worker' });
    await flush();
    const sub = (id: string, name: string) =>
      hooksOf(fake).PreToolUse[0].hooks[0](
        { hook_event_name: 'PreToolUse', session_id: 's', tool_name: name, tool_use_id: id, agent_id: 'sub-1' },
        id,
        { signal: AbortSignal.abort() },
      );
    expect(await sub('s1', 'Read')).toEqual(deny(SESSION_DENY_REASON));
    expect(await sub('s2', 'Bash')).toEqual(deny(DENY_REASON));
  });

  it('removes the left-out default tools from the model with disallowedTools', () => {
    const { runner, fake } = narrowed(['Read', DISPATCH_TOOL]);
    runner.start();
    expect(fake.calls[0].options.disallowedTools).toEqual([...SDK_SUBAGENT_TOOLS, ...ALLOWED_TOOLS.filter((t) => t !== 'Read' && t !== DISPATCH_TOOL)]);
  });

  it('removes only the SDK sub-agent tools for the default list', () => {
    const { runner, fake } = makeRunner();
    runner.start();
    expect(runner.allowedTools()).toEqual([...ALLOWED_TOOLS]);
    expect(fake.calls[0].options.disallowedTools).toEqual([...SDK_SUBAGENT_TOOLS]);
  });

  // IMM-2902: WebSearch is a server-side Anthropic tool.
  describe('web search by provider (IMM-2902)', () => {
    function on(provider: string | undefined) {
      const fake = fakeQuery();
      const runner = new Runner(makeMapper(), { cwd: '/work', provider, env: { PATH: '/bin' } }, () => undefined, fake.queryFn);
      runner.start();
      return { runner, options: fake.calls[0].options };
    }

    it.each([undefined, '', 'anthropic'])('offers WebSearch for provider %s', (provider) => {
      expect(on(provider).options.disallowedTools).not.toContain('WebSearch');
      expect(usesWebSearch(provider)).toBe(true);
    });

    it.each(['openai_compatible', 'ollama'])('does not offer WebSearch for provider %s, and keeps WebFetch', (provider) => {
      const { runner, options } = on(provider);
      expect(options.disallowedTools).toContain('WebSearch');
      expect(options.disallowedTools).not.toContain('WebFetch');
      expect(runner.allowedTools()).not.toContain('WebSearch');
      expect(usesWebSearch(provider)).toBe(false);
    });
  });

  // IMM-2788: ToolSearch's tool_reference result breaks llama.cpp chat templates.
  describe('tool search by provider (IMM-2788)', () => {
    function on(provider: string | undefined) {
      const fake = fakeQuery();
      const runner = new Runner(makeMapper(), { cwd: '/work', provider, env: { PATH: '/bin' } }, () => undefined, fake.queryFn);
      runner.start();
      return { runner, options: fake.calls[0].options };
    }

    it.each([undefined, '', 'anthropic'])('keeps ToolSearch and leaves the env alone for provider %s', (provider) => {
      const { runner, options } = on(provider);
      expect(runner.allowedTools()).toContain('ToolSearch');
      expect(options.disallowedTools).not.toContain('ToolSearch');
      expect(options.env).not.toHaveProperty(TOOL_SEARCH_ENV);
      expect(options.env).not.toHaveProperty(MAX_RETRIES_ENV);
    });

    it('turns tool search off for the anthropic provider when told to (IMM-2835)', () => {
      const fake = fakeQuery();
      const runner = new Runner(makeMapper(), { cwd: '/work', provider: 'anthropic', toolSearchOff: true, env: { PATH: '/bin' } }, () => undefined, fake.queryFn);
      runner.start();
      expect(fake.calls[0].options.env?.[TOOL_SEARCH_ENV]).toBe('false');
      expect(runner.allowedTools()).not.toContain('ToolSearch');
      expect(usesToolSearch('anthropic', true)).toBe(false);
      expect(usesToolSearch('anthropic', false)).toBe(true);
    });

    it.each(['openai_compatible', 'ollama'])('turns tool search off for provider %s', (provider) => {
      const { runner, options } = on(provider);
      expect(options.env?.[TOOL_SEARCH_ENV]).toBe('false');
      expect(options.env?.[MAX_RETRIES_ENV]).toBe('2');
      expect(runner.allowedTools()).not.toContain('ToolSearch');
      expect(runner.allowedTools()).toContain(DISPATCH_TOOL);
      expect(options.disallowedTools).toContain('ToolSearch');
    });

    it('keeps a retry budget the pod already set', () => {
      const fake = fakeQuery();
      const runner = new Runner(makeMapper(), { cwd: '/work', provider: 'ollama', env: { [MAX_RETRIES_ENV]: '7' } }, () => undefined, fake.queryFn);
      runner.start();
      expect(fake.calls[0].options.env?.[MAX_RETRIES_ENV]).toBe('7');
    });

    it('denies a ToolSearch call the model still makes', async () => {
      const fake = fakeQuery();
      const runner = new Runner(makeMapper(), { cwd: '/work', provider: 'ollama' }, () => undefined, fake.queryFn);
      runner.start();
      expect(await pre(fake, 'ts-1', 'ToolSearch')).toEqual(deny(SESSION_DENY_REASON));
    });
  });

  it('an empty allowlist denies every tool', async () => {
    const { runner, fake } = narrowed([]);
    expect(runner.allowedTools()).toEqual([]);
    runner.start();
    for (const name of ALLOWED_TOOLS) expect(await pre(fake, `x-${name}`, name)).toEqual(deny(SESSION_DENY_REASON));
    expect(fake.calls[0].options.disallowedTools).toEqual([...SDK_SUBAGENT_TOOLS, ...ALLOWED_TOOLS]);
  });
});


describe('decisionFromWire (IMM-2063)', () => {
  const wire = (over: Record<string, unknown>) => create(PermissionDecisionSchema, { requestId: 'r', ...over });

  it('passes allow, message and suggestion ids through', () => {
    expect(decisionFromWire(wire({ allow: true, message: 'ok', suggestionIds: ['s0'], answeredBy: PermissionAnswerer.PERSON, answerer: 'u' }))).toEqual({
      allow: true,
      message: 'ok',
      suggestionIds: ['s0'],
      answeredBy: PermissionAnswerer.PERSON,
      answerer: 'u',
    });
  });

  it('keeps an AUTO answer so the resolution names Auto mode (IMM-2581)', () => {
    expect(decisionFromWire(wire({ allow: true, answeredBy: PermissionAnswerer.AUTO }))).toMatchObject({
      allow: true,
      answeredBy: PermissionAnswerer.AUTO,
      answerer: '',
    });
  });

  it('parses an edited input object', () => {
    expect(decisionFromWire(wire({ allow: true, updatedInput: '{"command":"ls -la"}' })).updatedInput).toEqual({ command: 'ls -la' });
  });

  it.each(['not json', '[1,2]', '"text"', '7', 'null'])('denies an edited input that is not a JSON object: %s', (updatedInput) => {
    // The audit is kept, so the resolution names who answered (IMM-2011).
    expect(decisionFromWire(wire({ allow: true, message: 'ok', updatedInput, answeredBy: PermissionAnswerer.PERSON, answerer: 'u' }))).toEqual({
      allow: false,
      message: BAD_INPUT_REASON,
      answeredBy: PermissionAnswerer.PERSON,
      answerer: 'u',
    });
  });
});

describe('offerSuggestions (IMM-2063)', () => {
  it('offers addRules allow and deny updates at session scope, and drops the rest', () => {
    const { offered, byId } = offerSuggestions([
      { type: 'addRules', rules: [{ toolName: 'Bash', ruleContent: 'npm test:*' }, { toolName: 'Read' }], behavior: 'allow', destination: 'projectSettings' },
      { type: 'addRules', rules: [{ toolName: 'Write' }], behavior: 'ask', destination: 'session' },
      { type: 'addRules', rules: [], behavior: 'allow', destination: 'session' },
      { type: 'setMode', mode: 'acceptEdits', destination: 'session' },
      { type: 'addDirectories', directories: ['/tmp'], destination: 'session' },
      { type: 'addRules', rules: [{ toolName: 'WebFetch' }], behavior: 'deny', destination: 'userSettings' },
    ]);
    expect(offered).toEqual([
      { suggestionId: 's0', allow: true, rule: 'allow Bash(npm test:*), Read for this session', toolName: '', ruleContent: '' },
      { suggestionId: 's1', allow: false, rule: 'deny WebFetch for this session', toolName: 'WebFetch', ruleContent: '' },
    ]);
    expect([...byId.values()].map((u) => u.destination)).toEqual(['session', 'session']);
  });

  it('offers nothing when the SDK suggests nothing', () => {
    expect(offerSuggestions(undefined).offered).toEqual([]);
  });
});

describe('answerFor (IMM-2015)', () => {
  const single = { question: 'Q?', header: 'H', multiSelect: false, options: [{ label: 'A', description: '' }, { label: 'B', description: '' }] };
  const multi = { ...single, multiSelect: true };
  it('gives one option, or the custom answer, for a single-select question', () => {
    expect(answerFor(single, { selected: ['B'], custom: '', discuss: false }).answer).toBe('B');
    expect(answerFor(single, { selected: [], custom: ' mine ', discuss: false }).answer).toBe('mine');
    // Only the first offered label counts, and an unoffered one is dropped.
    expect(answerFor(single, { selected: ['Z', 'B', 'A'], custom: 'x', discuss: false })).toEqual({
      question: 'Q?',
      selected: ['A'],
      custom: '',
      discuss: false,
      answer: 'A',
    });
  });
  it('joins a multiSelect answer with ", " in option order, without repeats', () => {
    expect(answerFor(multi, { selected: ['B', 'A', 'B'], custom: '', discuss: false }).answer).toBe('A, B');
  });
  it('answers discuss for discuss, for no reply and for an empty reply', () => {
    expect(answerFor(single, { selected: ['A'], custom: '', discuss: true })).toEqual({
      question: 'Q?',
      selected: [],
      custom: '',
      discuss: true,
      answer: DISCUSS_ANSWER,
    });
    expect(answerFor(single, undefined).answer).toBe(DISCUSS_ANSWER);
    expect(answerFor(multi, { selected: ['Z'], custom: '  ', discuss: false }).answer).toBe(DISCUSS_ANSWER);
  });
});

describe('readQuestions (IMM-2015)', () => {
  it('reads the SDK input, filling missing fields, and refuses an input with none', () => {
    expect(readQuestions({ questions: [{ question: 'Q?', options: [{ label: 'A' }, 7] }, 'junk'] })).toEqual([
      { question: 'Q?', header: '', multiSelect: false, options: [{ label: 'A', description: '' }] },
    ]);
    expect(readQuestions({})).toBeUndefined();
    expect(readQuestions({ questions: [] })).toBeUndefined();
    expect(readQuestions({ questions: ['x'] })).toBeUndefined();
  });
});

describe('interrupting a turn (IMM-2026)', () => {
  const toolResultFrame = (id: string) => ({ type: 'user', parent_tool_use_id: null, message: { content: [{ type: 'tool_result', tool_use_id: id }] } });
  // What the CLI sends for an aborted turn: an error result (sdk.d.ts,
  // SDKResultError). Its exact subtype after an interrupt is unverified
  // against a real CLI; the mapper keys on is_error, not the subtype.
  const abortedResult = () => ({ type: 'result', subtype: 'error_during_execution', is_error: true, num_turns: 1, errors: ['aborted'] });

  /** [kind, prompt id, turn id, success, error, failure] per turn event, in order. */
  function shape(events: AgentEvent[]): unknown[][] {
    return events.flatMap((e) => {
      switch (e.kind.case) {
        case 'promptConsumed':
          return [['consumed', e.kind.value.promptId]];
        case 'turnStarted':
          return [['started', e.kind.value.promptId, e.kind.value.turnId]];
        case 'turnCompleted':
          return [['completed', e.kind.value.promptId, e.kind.value.turnId, e.kind.value.success, e.kind.value.error, e.kind.value.failure]];
        default:
          return [];
      }
    });
  }
  function setup(fold: boolean) {
    const fake = fakeQuery({ fold });
    const events: AgentEvent[] = [];
    const runner = new Runner(makeMapper(), { cwd: '/work' }, (ev) => events.push(ev), fake.queryFn);
    runner.start();
    return { runner, events, fake };
  }

  it('interrupts the running turn, fails it and the prompt folded into it as TURN_INTERRUPTED, and keeps the session for the next prompt', async () => {
    const { runner, events, fake } = setup(true);
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantToolUse('t1', 'Read'));
    await flush();
    runner.prompt('p2', 'two');
    await flush();
    fake.feed(toolResultFrame('t1'));
    fake.feed(assistantText('working'));
    await flush();

    await expect(runner.interruptTurn('turn-1')).resolves.toBe(true);
    expect(fake.query.interrupt).toHaveBeenCalledOnce();
    fake.feed(abortedResult());
    await flush();
    const I = TurnFailure.TURN_INTERRUPTED;
    expect(shape(events)).toEqual([
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-1'],
      ['consumed', 'p2'],
      ['completed', 'p1', 'turn-1', false, TURN_INTERRUPTED_REASON, I],
      ['completed', 'p2', 'turn-1', false, TURN_INTERRUPTED_REASON, I],
    ]);

    // The query was neither closed nor ended: the next prompt runs in it.
    expect(fake.query.close).not.toHaveBeenCalled();
    runner.prompt('p3', 'three');
    await flush();
    fake.feed(assistantText('three done'));
    fake.feed(resultOk());
    await flush();
    expect(shape(events).slice(5)).toEqual([
      ['consumed', 'p3'],
      ['started', 'p3', 'turn-2'],
      ['completed', 'p3', 'turn-2', true, '', TurnFailure.UNSPECIFIED],
    ]);
    expect(fake.calls).toHaveLength(1);
    await runner.stop();
  });

  it('leaves a prompt the CLI has not taken in queued: it runs after the interrupted turn, once, not failed and not folded', async () => {
    const { runner, events, fake } = setup(false);
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantToolUse('t1', 'Read'));
    await flush();
    // Sent mid-turn, and the CLI does not fold: it waits, not taken in.
    runner.prompt('p2', 'two');
    await flush();

    await runner.interruptTurn('turn-1');
    fake.feed(abortedResult());
    await flush();
    const I = TurnFailure.TURN_INTERRUPTED;
    expect(shape(events)).toEqual([
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-1'],
      ['completed', 'p1', 'turn-1', false, TURN_INTERRUPTED_REASON, I],
    ]);
    // The CLI goes on to p2 as the next turn.
    fake.feed(assistantText('two done'));
    fake.feed(resultOk());
    await flush();
    expect(shape(events).slice(3)).toEqual([
      ['consumed', 'p2'],
      ['started', 'p2', 'turn-2'],
      ['completed', 'p2', 'turn-2', true, '', TurnFailure.UNSPECIFIED],
    ]);
    await runner.stop();
  });

  it('ignores an id that is not the running turn: nothing is sent to the CLI and a later failure is a plain one', async () => {
    const { runner, events, fake } = setup(false);
    // No turn at all.
    await expect(runner.interruptTurn('turn-1')).resolves.toBe(false);
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantText('one done'));
    fake.feed(resultOk());
    await flush();
    // The turn finished: a late interrupt for it is a no-op.
    await expect(runner.interruptTurn('turn-1')).resolves.toBe(false);
    runner.prompt('p2', 'two');
    await flush();
    fake.feed(assistantText('working'));
    await flush();
    // Another turn's id, and an empty one.
    await expect(runner.interruptTurn('turn-1')).resolves.toBe(false);
    await expect(runner.interruptTurn('')).resolves.toBe(false);
    expect(fake.query.interrupt).not.toHaveBeenCalled();
    // p2's turn fails on its own: not marked interrupted.
    fake.feed(abortedResult());
    await flush();
    const completed = shape(events).filter((s) => s[0] === 'completed' && s[1] === 'p2');
    expect(completed).toHaveLength(1);
    expect(completed[0]![5]).toBe(TurnFailure.UNSPECIFIED);
    expect(completed[0]![4]).not.toBe(TURN_INTERRUPTED_REASON);
    await runner.stop();
  });

  it('keeps a turn that finished before the abort landed a success', async () => {
    const { runner, events, fake } = setup(false);
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantText('one done'));
    await flush();
    await runner.interruptTurn('turn-1');
    // The result was already on its way: success stays success.
    fake.feed(resultOk());
    await flush();
    expect(shape(events).filter((s) => s[0] === 'completed')).toEqual([['completed', 'p1', 'turn-1', true, '', TurnFailure.UNSPECIFIED]]);
    await runner.stop();
  });

  // The shape the bundled CLI gives an aborted turn: a success result
  // (sdk.d.ts SDKResultSuccess: subtype success, is_error false) whose
  // terminal_reason (sdk.d.ts TerminalReason) is aborted_streaming or
  // aborted_tools.
  const abortedSuccess = (reason: string) => ({ type: 'result', subtype: 'success', is_error: false, result: '', num_turns: 1, terminal_reason: reason });

  for (const reason of ['aborted_streaming', 'aborted_tools']) {
    it(`closes a marked turn as TURN_INTERRUPTED on a success-shaped result with terminal_reason ${reason}`, async () => {
      const { runner, events, fake } = setup(false);
      runner.prompt('p1', 'one');
      await flush();
      fake.feed(assistantToolUse('t1', 'Read'));
      await flush();
      await runner.interruptTurn('turn-1');
      fake.feed(abortedSuccess(reason));
      await flush();
      expect(shape(events).filter((s) => s[0] === 'completed')).toEqual([['completed', 'p1', 'turn-1', false, TURN_INTERRUPTED_REASON, TurnFailure.TURN_INTERRUPTED]]);
      await runner.stop();
    });

    it(`does not relabel an unmarked turn whose result says ${reason}`, async () => {
      const { runner, events, fake } = setup(false);
      runner.prompt('p1', 'one');
      await flush();
      fake.feed(assistantToolUse('t1', 'Read'));
      await flush();
      fake.feed(abortedSuccess(reason));
      await flush();
      expect(shape(events).filter((s) => s[0] === 'completed')).toEqual([['completed', 'p1', 'turn-1', true, '', TurnFailure.UNSPECIFIED]]);
      await runner.stop();
    });
  }

  it('does not carry an interrupt that lost the race into the next turn', async () => {
    const { runner, events, fake } = setup(false);
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantText('one done'));
    await flush();
    await runner.interruptTurn('turn-1');
    fake.feed(resultOk());
    await flush();
    runner.prompt('p2', 'two');
    await flush();
    fake.feed(assistantText('working'));
    fake.feed(abortedResult());
    await flush();
    const completed = shape(events).filter((s) => s[0] === 'completed');
    expect(completed.map((c) => [c[1], c[3], c[5]])).toEqual([
      ['p1', true, TurnFailure.UNSPECIFIED],
      ['p2', false, TurnFailure.UNSPECIFIED],
    ]);
    await runner.stop();
  });

  it('forgets the mark when the CLI refuses the interrupt, so the turn is not mislabelled later', async () => {
    const { runner, events, fake } = setup(false);
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantToolUse('t1', 'Read'));
    await flush();
    fake.query.interrupt = vi.fn(async () => {
      throw new Error('control request failed');
    });
    await expect(runner.interruptTurn('turn-1')).resolves.toBe(false);
    fake.feed(abortedResult());
    await flush();
    const completed = shape(events).filter((s) => s[0] === 'completed');
    expect(completed[0]![5]).toBe(TurnFailure.UNSPECIFIED);
    await runner.stop();
  });

  it('does nothing once the session is stopped', async () => {
    const { runner, fake } = setup(false);
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantToolUse('t1', 'Read'));
    await flush();
    await runner.stop();
    const after = vi.fn(async () => undefined);
    fake.query.interrupt = after;
    await expect(runner.interruptTurn('turn-1')).resolves.toBe(false);
    expect(after).not.toHaveBeenCalled();
  });
});

// The rule gate shared with Huddle's server (IMM-2417): server/testdata/rule_gate.json
// holds the command runners and a table of rules with whether this harness
// enforces each; server/permissionrules_test.go checks the same file against
// the server's own gate, so the two lists cannot drift apart.
describe('rule gate shared with the server (IMM-2417)', () => {
  const gate = JSON.parse(readFileSync(join(__dirname, '../../../server/testdata/rule_gate.json'), 'utf8')) as {
    runners: string[];
    cases: { tool: string; content: string; harness: boolean }[];
  };
  it('lists the same command runners', () => {
    expect([...COMMAND_RUNNERS].sort()).toEqual([...gate.runners].sort());
  });
  it('enforces exactly the rules the table says', () => {
    for (const c of gate.cases) {
      const rule = c.content ? { toolName: c.tool, ruleContent: c.content } : { toolName: c.tool };
      expect(ruleMatchable(rule), `${c.tool}(${JSON.stringify(c.content)})`).toBe(c.harness);
    }
  });

  // IMM-2921: a rule's command word may hold slashes and matches literally.
  it('matches an absolute-path command word literally', () => {
    const rule = { toolName: 'Bash', ruleContent: '/opt/huddle-browser/browse go:*' };
    expect(ruleMatchable(rule)).toBe(true);
    const m = (command: string) => ruleMatches(rule, 'Bash', { command });
    expect(m('/opt/huddle-browser/browse go 3')).toBe(true);
    for (const c of ['browse go 3', '~/.local/bin/browse go 3', '/opt/huddle-browser/../../tmp/browse go 3', '/opt/huddle-browser/browsex go 3', '/opt/huddle-browser/browse go 3; y']) {
      expect(m(c), c).toBe(false);
    }
  });

  // IMM-2580: compound Bash commands by parts, the table's "compound" cases.
  it('allows exactly the compound commands the table says', () => {
    const g = JSON.parse(readFileSync(join(__dirname, '../../../server/testdata/rule_gate.json'), 'utf8')) as {
      tree: { dirs: string[]; outside: string; symlinks: Record<string, string> };
      compound: { rules: string[]; command: string; allowed: boolean; note?: string }[];
    };
    expect(g.compound.length).toBeGreaterThanOrEqual(80);
    const real = mkdtempSync(join(tmpdir(), 'compound-gate-'));
    try {
      const work = join(real, 'work');
      const out = join(real, g.tree.outside);
      for (const d of g.tree.dirs) mkdirSync(join(work, d), { recursive: true });
      mkdirSync(out, { recursive: true });
      for (const [name, target] of Object.entries(g.tree.symlinks)) symlinkSync(target, join(work, name));
      // The working directory itself is reached through a symlink.
      const link = join(real, 'work-link');
      symlinkSync(work, link);
      let allowed = 0;
      let refused = 0;
      for (const c of g.compound) {
        const command = c.command.split('{WORK}').join(link).split('{OUT}').join(out);
        const rules = c.rules.map((ruleContent) => ({ toolName: 'Bash', ruleContent }));
        const got = bashAllowedByRules(rules, command, link, undefined, link) !== undefined;
        expect(got, `${JSON.stringify(c.command)} ${c.note ?? ''} with ${JSON.stringify(c.rules)}`).toBe(c.allowed);
        if (c.allowed) allowed++;
        else refused++;
      }
      expect(allowed).toBeGreaterThanOrEqual(20);
      expect(refused).toBeGreaterThanOrEqual(40);
    } finally {
      rmSync(real, { recursive: true, force: true });
    }
  });
});

describe('compacting the context on request (IMM-2455)', () => {
  const idle = { type: 'system', subtype: 'session_state_changed', state: 'idle' };
  const running = { type: 'system', subtype: 'session_state_changed', state: 'running' };

  /** A runner over a fake query whose getContextUsage answers fills in turn. */
  function setup(opts: { unattended?: boolean; fills?: number[] } = {}) {
    const fake = fakeQuery();
    const fills = [...(opts.fills ?? [150_000, 30_000])];
    const getContextUsage = vi.fn(async (_o?: { detail?: 'summary' | 'full' }) => ({
      totalTokens: fills.shift() ?? 0,
      rawMaxTokens: 200_000,
      maxTokens: 167_000,
      percentage: 0,
      model: 'test-model',
    }));
    (fake.query as QueryHandle).getContextUsage = getContextUsage;
    const events: AgentEvent[] = [];
    const runner = new Runner(makeMapper(), { cwd: '/work', unattended: opts.unattended }, (ev) => events.push(ev), fake.queryFn);
    runner.start();
    return { runner, events, fake, getContextUsage };
  }

  /** Run prompt id to a finished turn, the CLI idle after it. */
  async function turn(r: ReturnType<typeof setup>, id: string): Promise<void> {
    r.runner.prompt(id, id);
    await flush();
    r.fake.feed(assistantText(`${id} done`));
    r.fake.feed(resultOk());
    r.fake.feed(idle);
    await flush();
    await flush();
  }

  const compactions = (events: AgentEvent[]) => events.filter((e) => e.kind.case === 'compaction').map((e) => kind<Compaction>(e, 'compaction'));
  const fills = (events: AgentEvent[]) => events.filter((e) => e.kind.case === 'contextUsage').map((e) => kind<ContextUsage>(e, 'contextUsage'));
  const hook = (fake: ReturnType<typeof fakeQuery>, name: string, input: Record<string, unknown>) =>
    hooksOf(fake)[name]![0]!.hooks[0]!({ hook_event_name: name, session_id: 's', ...input }, undefined, { signal: new AbortController().signal });

  it('reads the fill after a turn, sends /compact when idle, holds prompts until it closes, and the fill drops', async () => {
    const r = setup();
    const { runner, events, fake, getContextUsage } = r;
    await turn(r, 'p1');
    expect(getContextUsage).toHaveBeenCalledWith({ detail: 'summary' });
    expect(fills(events)).toEqual([expect.objectContaining({ usedTokens: 150_000n, windowTokens: 200_000n, estimated: true, model: 'test-model' })]);

    runner.compactContext('c1');
    runner.prompt('p2', 'two');
    await flush();
    const pushed = await take(fake.calls[0].prompt, 2);
    // p1, then /compact; p2 waits for the compaction.
    expect(pushed.map((m) => m.message.content)).toEqual(['p1', COMPACT_COMMAND]);
    const next = fake.calls[0].prompt[Symbol.asyncIterator]().next();
    expect(await settled(next)).toBe(HELD);

    await hook(fake, 'PreCompact', { trigger: 'manual', custom_instructions: null });
    await hook(fake, 'PostCompact', { trigger: 'manual', compact_summary: 'summary' });
    expect(compactions(events)).toEqual([
      expect.objectContaining({ phase: CompactionPhase.STARTED, trigger: CompactionTrigger.MANUAL, requestId: 'c1', error: '' }),
      expect.objectContaining({ phase: CompactionPhase.FINISHED, trigger: CompactionTrigger.MANUAL, requestId: 'c1', error: '' }),
    ]);
    const before = events.length;
    fake.feed({ type: 'result', is_error: false, num_turns: 0, result: '' });
    await flush();
    await flush();
    // The command ran no turn: main is idle again, and the fill is read again.
    const after = events.slice(before);
    expect(after.filter((e) => e.kind.case === 'turnStarted' || e.kind.case === 'turnCompleted')).toEqual([]);
    expect(kind<StateChanged>(after.find((e) => e.kind.case === 'stateChanged')!, 'stateChanged').state).toBe(AgentState.IDLE);
    expect(compactions(events)).toHaveLength(2);
    expect(fills(events).map((f) => f.usedTokens)).toEqual([150_000n, 30_000n]);
    // And p2 goes now.
    expect((await next).value?.message.content).toBe('two');
    await runner.stop();
  });

  it('refuses while a prompt was sent and its turn has not started, and during a stop', async () => {
    const r = setup();
    await turn(r, 'p1');
    // Sent, and nothing heard yet: in flight, no turn open.
    r.runner.prompt('p2', 'two');
    await flush();
    r.runner.compactContext('c1');
    expect(compactions(r.events).at(-1)).toMatchObject({ requestId: 'c1', error: COMPACT_BUSY_REASON });
    r.fake.feed(assistantText('two done'));
    r.fake.feed(resultOk());
    r.fake.feed(idle);
    await flush();
    await flush();
    // A stop under way: refused as stopped.
    const stopping = r.runner.stop();
    r.runner.compactContext('c2');
    expect(compactions(r.events).at(-1)).toMatchObject({ requestId: 'c2', error: COMPACT_STOPPED_REASON });
    await stopping;
  });

  it('refuses while a turn nobody prompted is open', async () => {
    const r = setup();
    await turn(r, 'p1');
    // A turn the CLI runs on its own (a background task's result), with no prompt in flight.
    r.fake.feed(running);
    r.fake.feed(assistantText('a background result'));
    await flush();
    r.fake.feed(idle);
    await flush();
    r.runner.compactContext('c1');
    expect(compactions(r.events).at(-1)).toMatchObject({ requestId: 'c1', error: COMPACT_BUSY_REASON });
    await r.runner.stop();
  });

  it('refuses while a turn is open, sending nothing to the CLI', async () => {
    const r = setup();
    const { runner, events, fake } = r;
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantText('working'));
    await flush();
    runner.compactContext('c1');
    expect(compactions(events)).toEqual([expect.objectContaining({ phase: CompactionPhase.FINISHED, requestId: 'c1', error: COMPACT_BUSY_REASON })]);
    fake.feed(resultOk());
    await flush();
    runner.prompt('p2', 'two');
    await flush();
    expect((await take(fake.calls[0].prompt, 2)).map((m) => m.message.content)).toEqual(['one', 'two']);
    await runner.stop();
  });

  it('refuses while a prompt is queued here, and while the CLI has not handed its turn over', async () => {
    const r = setup();
    const { runner, events, fake } = r;
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantText('one done'));
    fake.feed(resultOk());
    await flush();
    // The turn closed but the CLI has not said idle.
    runner.compactContext('c1');
    expect(compactions(events).at(-1)).toMatchObject({ requestId: 'c1', error: `${COMPACT_BUSY_REASON}: the agent has not handed its turn over yet` });
    await runner.stop();
  });

  it('refuses a second compaction while one runs, and an unattended session', async () => {
    const r = setup();
    await turn(r, 'p1');
    r.runner.compactContext('c1');
    r.runner.compactContext('c2');
    expect(compactions(r.events)).toEqual([expect.objectContaining({ phase: CompactionPhase.FINISHED, requestId: 'c2', error: COMPACT_RUNNING_REASON })]);
    await r.runner.stop();
    // c1 ends with the session.
    expect(compactions(r.events).at(-1)).toMatchObject({ requestId: 'c1', error: COMPACT_STOPPED_MID_REASON });
    expect(r.runner.compacts()).toBe(true);

    const u = setup({ unattended: true });
    expect(u.runner.compacts()).toBe(false);
    u.runner.compactContext('c3');
    expect(compactions(u.events)).toEqual([expect.objectContaining({ requestId: 'c3', error: COMPACT_UNATTENDED_REASON })]);
    await u.runner.stop();
    u.runner.compactContext('c4');
    expect(compactions(u.events).at(-1)).toMatchObject({ requestId: 'c4', error: COMPACT_STOPPED_REASON });
  });

  it('fails a /compact the CLI closed without compacting, with an error result\'s own text', async () => {
    const r = setup();
    await turn(r, 'p1');
    r.runner.compactContext('c1');
    await flush();
    r.fake.feed({ type: 'result', is_error: false, num_turns: 0, result: '' });
    await flush();
    expect(compactions(r.events)).toEqual([expect.objectContaining({ phase: CompactionPhase.FINISHED, requestId: 'c1', error: COMPACT_NOT_DONE_REASON })]);
    r.runner.compactContext('c2');
    await flush();
    r.fake.feed({ type: 'result', is_error: true, num_turns: 0, result: 'Not enough messages to compact.' });
    await flush();
    expect(compactions(r.events).at(-1)).toMatchObject({ requestId: 'c2', error: 'Not enough messages to compact.' });
    await r.runner.stop();
  });

  it('fails on a failed compact status, once, and settles on the result after it', async () => {
    const r = setup();
    await turn(r, 'p1');
    r.runner.compactContext('c1');
    await flush();
    await hook(r.fake, 'PreCompact', { trigger: 'manual', custom_instructions: null });
    r.fake.feed({ type: 'system', subtype: 'status', status: null, compact_result: 'failed', compact_error: 'the provider refused' });
    r.fake.feed({ type: 'result', is_error: false, num_turns: 0, result: '' });
    await flush();
    expect(compactions(r.events)).toEqual([
      expect.objectContaining({ phase: CompactionPhase.STARTED, requestId: 'c1' }),
      expect.objectContaining({ phase: CompactionPhase.FINISHED, requestId: 'c1', error: 'the provider refused' }),
    ]);
    await r.runner.stop();
  });

  it('does not settle on an idle that comes between PreCompact and PostCompact', async () => {
    const r = setup();
    await turn(r, 'p1');
    r.runner.compactContext('c1');
    await flush();
    r.fake.feed(running);
    await flush();
    await hook(r.fake, 'PreCompact', { trigger: 'manual', custom_instructions: null });
    r.fake.feed(idle);
    await flush();
    await flush();
    expect(compactions(r.events).map((c) => [c.phase, c.requestId, c.error])).toEqual([[CompactionPhase.STARTED, 'c1', '']]);
    await hook(r.fake, 'PostCompact', { trigger: 'manual', compact_summary: 's' });
    r.fake.feed(running);
    r.fake.feed(idle);
    await flush();
    await flush();
    expect(compactions(r.events).map((c) => [c.phase, c.requestId, c.error])).toEqual([
      [CompactionPhase.STARTED, 'c1', ''],
      [CompactionPhase.FINISHED, 'c1', ''],
    ]);
    // Settled: a prompt goes now.
    r.runner.prompt('p2', 'two');
    await flush();
    expect((await take(r.fake.calls[0].prompt, 3)).map((m) => m.message.content)).toEqual(['p1', COMPACT_COMMAND, 'two']);
    await r.runner.stop();
  });

  it('settles on the CLI going idle after running when no result comes', async () => {
    const r = setup();
    await turn(r, 'p1');
    r.runner.compactContext('c1');
    r.runner.prompt('p2', 'two');
    await flush();
    // An idle before the CLI said running is the state it was already in.
    r.fake.feed(idle);
    await flush();
    expect(compactions(r.events)).toEqual([]);
    r.fake.feed(running);
    await hook(r.fake, 'PreCompact', { trigger: 'manual', custom_instructions: null });
    await hook(r.fake, 'PostCompact', { trigger: 'manual', compact_summary: 's' });
    r.fake.feed(idle);
    await flush();
    await flush();
    expect(compactions(r.events).map((c) => [c.phase, c.requestId, c.error])).toEqual([
      [CompactionPhase.STARTED, 'c1', ''],
      [CompactionPhase.FINISHED, 'c1', ''],
    ]);
    expect((await take(r.fake.calls[0].prompt, 3)).map((m) => m.message.content)).toEqual(['p1', COMPACT_COMMAND, 'two']);
    await r.runner.stop();
  });

  it('fails a compaction its query ends under', async () => {
    const r = setup();
    await turn(r, 'p1');
    r.runner.compactContext('c1');
    await flush();
    (r.fake.query.close as () => void)();
    await flush();
    await flush();
    expect(compactions(r.events).at(-1)).toMatchObject({ requestId: 'c1', error: COMPACT_QUERY_ENDED_REASON });
  });

  it('fails a compaction the CLI says nothing about within the bound, and moves the queue on', async () => {
    const r = setup();
    await turn(r, 'p1');
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      r.runner.compactContext('c1');
      r.runner.prompt('p2', 'two');
      vi.advanceTimersByTime(COMPACT_BOUND_MS - 1);
      expect(compactions(r.events)).toEqual([]);
      vi.advanceTimersByTime(1);
      expect(compactions(r.events)).toEqual([expect.objectContaining({ requestId: 'c1', error: COMPACT_TIMEOUT_REASON })]);
    } finally {
      vi.useRealTimers();
    }
    expect((await take(r.fake.calls[0].prompt, 3)).map((m) => m.message.content)).toEqual(['p1', COMPACT_COMMAND, 'two']);
    await r.runner.stop();
  });

  it('keeps the COMPACTING activity off main once a refused or failed compaction is settled', async () => {
    const r = setup();
    await turn(r, 'p1');
    r.runner.compactContext('c1');
    await flush();
    await hook(r.fake, 'PreCompact', { trigger: 'manual', custom_instructions: null });
    r.fake.feed({ type: 'result', is_error: true, num_turns: 0, result: 'boom' });
    await flush();
    const main = r.runner['mapper'].snapshot('r').agents.find((a) => a.agentId === MAIN)!;
    expect(main.activity).toBe(Activity.UNSPECIFIED);
    expect(main.state).toBe(AgentState.IDLE);
    await r.runner.stop();
  });
});

describe('dispatch_agent (IMM-2655)', () => {
  function dispatching(opts: Partial<RunnerOptions> = {}) {
    const fake = fakeQuery();
    const events: AgentEvent[] = [];
    const sent: Array<{ requestId: string; toolCallId: string }> = [];
    const cancels: string[] = [];
    const detaches: string[] = [];
    const broker = new DispatchBroker(
      (req) => {
        sent.push({ requestId: req.requestId, toolCallId: req.toolCallId });
        return true;
      },
      undefined,
      (id) => {
        cancels.push(id);
        return true;
      },
      undefined,
      (id) => {
        detaches.push(id);
        return true;
      },
    );
    const runner = new Runner(makeMapper(), { cwd: '/work', dispatch: broker, ...opts }, (ev) => events.push(ev), fake.queryFn);
    return { runner, events, fake, broker, sent, cancels, detaches };
  }

  async function pre(fake: ReturnType<typeof fakeQuery>, id: string, name: string, toolInput?: unknown) {
    return hooksOf(fake).PreToolUse[0].hooks[0](
      { hook_event_name: 'PreToolUse', session_id: 's', tool_name: name, tool_use_id: id, tool_input: toolInput },
      id,
      { signal: AbortSignal.abort() },
    );
  }

  // What a promise holds once the microtasks have run, or PENDING: a hung call
  // fails on that at once, not by a test timeout.
  async function peek<T>(p: Promise<T>): Promise<T | 'PENDING'> {
    await new Promise((r) => setImmediate(r));
    return Promise.race([p, Promise.resolve('PENDING' as const)]);
  }

  it('gives a call without _meta the tool use id the PreToolUse hook saw, matched by prompt', async () => {
    const { runner, fake, broker, sent } = dispatching();
    runner.start();
    await pre(fake, 'toolu_hook', DISPATCH_TOOL, { prompt: 'scan the logs' });
    await pre(fake, 'toolu_other', DISPATCH_TOOL, { prompt: 'something else' });
    const call = runDispatchTool(broker, { prompt: 'scan the logs' }, {});
    expect(sent[0].toolCallId).toBe('toolu_hook');
    broker.failAll();
    await peek(call);
    await runner.stop();
  });

  it('keeps TaskStop allowed and offered', async () => {
    const { runner, fake } = dispatching();
    runner.start();
    expect(runner.allowedTools()).toContain('TaskStop');
    expect(fake.calls[0].options.disallowedTools).not.toContain('TaskStop');
    await runner.stop();
  });

  const resultRow = (id: string, error?: string) => create(DispatchResultSchema, { requestId: id, ...(error ? { error } : { text: 'child reply' }) });

  it('removes exactly the SDK sub-agent tools, by name (a literal pin)', () => {
    expect([...SDK_SUBAGENT_TOOLS]).toEqual(['Agent', 'Task', 'ListAgents', 'SendMessage']);
  });

  it('registers the huddle MCP server, allows the tool, and offers no in-process sub-agent tool', async () => {
    const { runner, fake } = dispatching();
    runner.start();
    const options = fake.calls[0].options;
    expect(Object.keys(options.mcpServers ?? {})).toEqual(['huddle']);
    expect(runner.allowedTools()).toContain(DISPATCH_TOOL);
    for (const name of SDK_SUBAGENT_TOOLS) {
      expect(options.disallowedTools).toContain(name);
      expect(runner.allowedTools()).not.toContain(name);
      // Denied by the hook as well, in case the CLI offers it anyway.
      expect(await pre(fake, `x-${name}`, name)).toEqual({
        hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'deny', permissionDecisionReason: DENY_REASON },
      });
    }
    expect(await pre(fake, 'd1', DISPATCH_TOOL)).toEqual({ hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'allow' } });
    await runner.stop();
  });

  it('offers no dispatch tool to an unattended session, whatever the broker', async () => {
    const { runner, fake } = dispatching({ unattended: true });
    runner.start();
    const options = fake.calls[0].options;
    expect(options.mcpServers).toBeUndefined();
    expect(options.tools).toEqual([]);
    expect(runner.allowedTools()).toEqual([]);
    expect(options.disallowedTools).toContain(DISPATCH_TOOL);
    expect(await pre(fake, 'd1', DISPATCH_TOOL)).toMatchObject({ hookSpecificOutput: { permissionDecision: 'deny' } });
    await runner.stop();
  });

  it('offers no dispatch tool to a session whose allowlist leaves it out, or that has no broker', async () => {
    const narrow = dispatching({ allowedTools: ['Read'] });
    narrow.runner.start();
    expect(narrow.fake.calls[0].options.mcpServers).toBeUndefined();
    await narrow.runner.stop();
    const { runner, fake } = makeRunner();
    runner.start();
    expect(fake.calls[0].options.mcpServers).toBeUndefined();
    await runner.stop();
  });

  it('interrupting the turn detaches its pending dispatch requests, keeps the children and ends the calls ok (IMM-3096)', async () => {
    const { runner, fake, broker, sent, cancels, detaches } = dispatching();
    runner.start();
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantText('working'));
    await flush();
    const call = runDispatchTool(broker, { prompt: 'go', background: false }, {});
    expect(sent).toHaveLength(1);
    await expect(runner.interruptTurn('turn-1', true)).resolves.toBe(true);
    const res = await peek(call);
    expect(res).not.toHaveProperty('isError');
    expect(res).toMatchObject({ content: [{ text: expect.stringContaining('continues in the background') }] });
    expect(detaches).toEqual([sent[0].requestId]);
    expect(cancels).toEqual([]);
    // Kept until the server answers the detach.
    expect(broker.size()).toBe(1);
    expect(fake.query.interrupt).toHaveBeenCalledOnce();
  });

  it('Cancel turn (no detach_children) cancels the pending dispatch requests, as before IMM-3096', async () => {
    const { runner, fake, broker, sent, cancels, detaches } = dispatching();
    runner.start();
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantText('working'));
    await flush();
    const call = runDispatchTool(broker, { prompt: 'go', background: false }, {});
    await expect(runner.interruptTurn('turn-1')).resolves.toBe(true);
    expect(await peek(call)).toMatchObject({ isError: true });
    expect(cancels).toEqual([sent[0].requestId]);
    expect(detaches).toEqual([]);
    expect(broker.size()).toBe(0);
  });

  it('a Cancel turn whose abort arrives during the interrupt still cancels, never detaches', async () => {
    const { runner, fake, broker, sent, cancels, detaches } = dispatching();
    runner.start();
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantText('working'));
    await flush();
    const ac = new AbortController();
    (fake.query.interrupt as unknown as { mockImplementation(f: () => Promise<void>): void }).mockImplementation(async () => {
      ac.abort();
    });
    const call = runDispatchTool(broker, { prompt: 'go', background: false }, { signal: ac.signal });
    await expect(runner.interruptTurn('turn-1')).resolves.toBe(true);
    expect(await peek(call)).toMatchObject({ isError: true });
    expect(cancels).toEqual([sent[0].requestId]);
    expect(detaches).toEqual([]);
  });

  it('an abort the interrupt itself causes detaches instead of cancelling (IMM-3096)', async () => {
    const { runner, fake, broker, sent, cancels, detaches } = dispatching();
    runner.start();
    runner.prompt('p1', 'one');
    await flush();
    fake.feed(assistantText('working'));
    await flush();
    const ac = new AbortController();
    // The CLI aborts the tool call while Query.interrupt() is still running.
    (fake.query.interrupt as unknown as { mockImplementation(f: () => Promise<void>): void }).mockImplementation(async () => {
      ac.abort();
    });
    const call = runDispatchTool(broker, { prompt: 'go', background: false }, { signal: ac.signal });
    await expect(runner.interruptTurn('turn-1', true)).resolves.toBe(true);
    expect(await peek(call)).not.toHaveProperty('isError');
    expect(detaches).toEqual([sent[0].requestId]);
    expect(cancels).toEqual([]);
  });

  it('an interrupt the runner refuses cancels nothing (IMM-2659)', async () => {
    const { runner, broker, cancels } = dispatching();
    runner.start();
    const call = runDispatchTool(broker, { prompt: 'go', background: false }, {});
    await expect(runner.interruptTurn('no-such-turn')).resolves.toBe(false);
    expect(await peek(call)).toBe('PENDING');
    expect(cancels).toEqual([]);
  });

  it('a stop while a dispatch is pending ends the call without a hang', async () => {
    const { runner, fake, broker } = dispatching();
    runner.start();
    const call = runDispatchTool(broker, { prompt: 'go', background: false }, {});
    expect(broker.size()).toBe(1);
    await runner.stop();
    // Settled by the stop itself, not by a timeout: peek, then size.
    expect(await peek(call)).toMatchObject({ isError: true });
    expect(broker.size()).toBe(0);
    expect(fake.query.close).toHaveBeenCalled();
  });

  it('a session that ends on its own while a dispatch is pending leaves nothing pending', async () => {
    const { runner, fake, broker } = dispatching();
    const done = runner.start();
    const call = runDispatchTool(broker, { prompt: 'go' }, {});
    fake.query.close();
    await done;
    expect(await peek(call)).toMatchObject({ isError: true });
    expect(broker.size()).toBe(0);
  });

  it('a pending dispatch keeps the session busy for a swap, and its result clears it', async () => {
    const { runner, broker, sent } = dispatching();
    runner.start();
    const busy = (): string | undefined =>
      (runner as unknown as { busyReason(seg: unknown): string | undefined }).busyReason({ tasks: [], state: 'idle', sent: true });
    expect(busy()).toBeUndefined();
    const call = runDispatchTool(broker, { prompt: 'go' }, {});
    expect(busy()).toContain('1 sub-agent(s) wait for a result');
    broker.resolve(resultRow(sent[0].requestId));
    await expect(call).resolves.toMatchObject({ content: [{ text: 'child reply' }] });
    expect(busy()).toBeUndefined();
    await runner.stop();
  });

  it('shows the dispatch as an ordinary tool call: started, then finished from the tool result', () => {
    const mapper = makeMapper();
    mapper.message({ type: 'system', subtype: 'init', session_id: 's' });
    const started = mapper.message({
      type: 'assistant',
      parent_tool_use_id: null,
      message: { content: [{ type: 'tool_use', id: 'toolu_d', name: DISPATCH_TOOL, input: { prompt: 'scan', agent_type: 'explorer' } }] },
    });
    const ts = kind<ToolStarted>(started.find((e) => e.kind.case === 'toolStarted') as AgentEvent, 'toolStarted');
    expect(ts).toMatchObject({ toolCallId: 'toolu_d', name: DISPATCH_TOOL });
    expect(ts.inputSummary).toContain('explorer');
    const done = mapper.message({ type: 'user', message: { content: [{ type: 'tool_result', tool_use_id: 'toolu_d', is_error: false }] } });
    expect(kind<ToolFinished>(done.find((e) => e.kind.case === 'toolFinished') as AgentEvent, 'toolFinished').status).toBe(ToolStatus.SUCCEEDED);
    const failed = makeMapper();
    failed.message({ type: 'system', subtype: 'init', session_id: 's' });
    failed.message({ type: 'assistant', parent_tool_use_id: null, message: { content: [{ type: 'tool_use', id: 'toolu_e', name: DISPATCH_TOOL, input: { prompt: 'p' } }] } });
    const bad = failed.message({ type: 'user', message: { content: [{ type: 'tool_result', tool_use_id: 'toolu_e', is_error: true }] } });
    expect(kind<ToolFinished>(bad.find((e) => e.kind.case === 'toolFinished') as AgentEvent, 'toolFinished').status).toBe(ToolStatus.ERRORED);
  });
});

describe('the session skills plugin (IMM-2879)', () => {
  const PLUGIN = '/sessions/huddle-skills';
  function withSkills(opts: { unattended?: boolean; allowedTools?: string[]; plugin?: () => string | undefined } = {}) {
    const fake = fakeQuery();
    const runner = new Runner(
      makeMapper(),
      { cwd: '/work', model: 'test-model', unattended: opts.unattended, allowedTools: opts.allowedTools, skillsPlugin: opts.plugin ?? (() => PLUGIN) },
      () => undefined,
      fake.queryFn,
    );
    return { runner, fake };
  }

  it('passes the folder as a local plugin and leaves settingSources empty, so no settings file is read', async () => {
    const { runner, fake } = withSkills();
    runner.start();
    const options = fake.calls[0].options;
    expect(options.plugins).toEqual([{ type: 'local', path: PLUGIN }]);
    expect(options.settingSources).toEqual([]);
    // The Skill tool stays offered and allowed.
    expect(options.disallowedTools).not.toContain('Skill');
    expect(runner.allowedTools()).toContain('Skill');
    const pre = fake.calls[0].options.hooks?.PreToolUse?.[0]?.hooks[0] as unknown as (i: unknown, id: string, o: unknown) => Promise<unknown>;
    expect(await pre({ hook_event_name: 'PreToolUse', session_id: 's', tool_name: 'Skill', tool_use_id: 's1', tool_input: {} }, 's1', { signal: AbortSignal.abort() })).toEqual({ hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'allow' } });
    await runner.stop();
  });

  it('is read when each query starts: none placed is no plugin', async () => {
    const { runner, fake } = withSkills({ plugin: () => undefined });
    runner.start();
    expect(fake.calls[0].options.plugins).toBeUndefined();
    await runner.stop();
  });

  it('gives an unattended session no plugin, and skills []', async () => {
    const { runner, fake } = withSkills({ unattended: true });
    runner.start();
    const options = fake.calls[0].options;
    expect(options.plugins).toBeUndefined();
    expect(options.skills).toEqual([]);
    await runner.stop();
  });

  it('gives a session whose allowlist leaves Skill out no plugin', async () => {
    const { runner, fake } = withSkills({ allowedTools: ['Read'] });
    runner.start();
    expect(fake.calls[0].options.plugins).toBeUndefined();
    await runner.stop();
  });

  describe('project volume mounts (IMM-3182)', () => {
    type Sys = { append?: string } | string | undefined;
    const mounts: VolumeMount[] = [
      { name: 'a', path: '/mnt/a', readOnly: false },
      { name: 'b', path: '/mnt/b', readOnly: true },
    ];
    const make = (opts: Omit<RunnerOptions, 'cwd'>, ms: VolumeMount[], repos: RepoOutcome[] = []) => {
      const fake = fakeQuery();
      const runner = new Runner(makeMapper(), { cwd: '/work', model: 'test-model', ...opts }, () => undefined, fake.queryFn);
      runner.setRepos(repos);
      runner.setVolumeMounts(ms);
      runner.start();
      return fake.calls[0].options as { systemPrompt?: Sys };
    };
    const line = 'Project volumes are mounted: /mnt/a, /mnt/b (read-only). They persist across sessions of the project. See session.md.';

    it('names the mounts after the repositories line in the appended prompt', () => {
      const o = make({ instructions: 'Reply in French.' }, mounts, [{ repository: 'o/r', path: '/repos/r', status: 'cloned', reason: '' }]);
      expect((o.systemPrompt as { append: string }).append).toBe(
        `Reply in French.\n\nLinked GitHub repositories are cloned under /repos: /repos/r. See session.md.\n\n${line}`,
      );
    });

    it('adds the line after a profile prompt too', () => {
      expect(make({ profile: 'coder', profilePrompt: 'PROFILE' }, mounts).systemPrompt).toBe(`PROFILE\n\n${line}`);
    });

    it('adds no line when nothing is mounted', () => {
      expect(make({}, []).systemPrompt).toBeUndefined();
      expect(make({ profile: 'coder', profilePrompt: 'PROFILE' }, []).systemPrompt).toBe('PROFILE');
    });
  });

  describe('linked repositories (IMM-3051)', () => {
    type Sys = { append?: string } | string | undefined;
    const outs: RepoOutcome[] = [
      { repository: 'o/a', path: '/repos/a', status: 'cloned', reason: '' },
      { repository: 'o/b', path: '/repos/b', status: 'updated', reason: '' },
      { repository: 'o/c', path: '/repos/c', status: 'failed', reason: 'auth failed' },
    ];
    const make = (opts: Omit<RunnerOptions, 'cwd'>, repos: RepoOutcome[]) => {
      const fake = fakeQuery();
      const runner = new Runner(makeMapper(), { cwd: '/work', model: 'test-model', ...opts }, () => undefined, fake.queryFn);
      runner.setRepos(repos);
      runner.start();
      const o = fake.calls[0].options as { systemPrompt?: Sys; additionalDirectories?: string[] };
      return o;
    };

    it('tells the agent where repositories are, and lists failures, in the appended prompt', () => {
      const o = make({ instructions: 'Reply in French.' }, outs);
      const append = (o.systemPrompt as { append: string }).append;
      expect(append).toContain('Reply in French.');
      expect(append).toContain('cloned under /repos: /repos/a, /repos/b. See session.md.');
      expect(append).toContain('Not cloned (do not retry blindly): o/c; see session.md');
      expect(append).not.toContain('auth failed');
    });

    it('sets the prompt from the line alone when there are no instructions', () => {
      const o = make({}, outs);
      expect((o.systemPrompt as { append: string }).append).toContain('/repos/a');
    });

    it('adds the line after a profile prompt too', () => {
      const o = make({ profile: 'coder', profilePrompt: 'PROFILE', instructions: 'Reply in French.' }, outs);
      expect(o.systemPrompt).toEqual(expect.stringMatching(/^PROFILE\n\nReply in French\.\n\nLinked GitHub repositories are cloned under \/repos: \/repos\/a, \/repos\/b\./));
    });

    it('adds only usable clones to additionalDirectories', () => {
      expect(make({}, outs).additionalDirectories).toEqual(['/usr/share/huddle/agent-docs', '/tmp/huddle-agent', '/repos/a', '/repos/b']);
    });

    it('adds no line and no directory when nothing cloned', () => {
      const o = make({}, [outs[2]]);
      expect(o.systemPrompt).toBeUndefined();
      expect(o.additionalDirectories).toEqual(['/usr/share/huddle/agent-docs', '/tmp/huddle-agent']);
      const p = make({ profile: 'coder', profilePrompt: 'PROFILE' }, [outs[2]]);
      expect(p.systemPrompt).toBe('PROFILE');
    });
  });
});

describe('session goal in the runner (IMM-3058)', () => {
  const V1 = '2026-12-04T10:00:00.123456Z';
  const V2 = '2026-12-04T10:05:00.000001Z';
  function goalRunner(opts: Partial<RunnerOptions> = {}, limit = 3) {
    const fake = fakeQuery();
    const sent: GoalOutcomeOut[] = [];
    const goal = new GoalEnforcer({ limit, send: (o) => (sent.push(o), true) });
    const runner = new Runner(makeMapper(), { cwd: '/work', goal, ...opts }, () => undefined, fake.queryFn);
    return { runner, fake, goal, sent };
  }
  const stopHooks = (fake: ReturnType<typeof fakeQuery>) => hooksOf(fake).Stop;
  // What the SDK does at a stop: every Stop matcher's hooks run, and any block wins.
  async function stop(fake: ReturnType<typeof fakeQuery>): Promise<Array<{ decision?: string; reason?: string }>> {
    const out: Array<{ decision?: string; reason?: string }> = [];
    for (const m of stopHooks(fake)) {
      for (const h of m.hooks) out.push((await h({ hook_event_name: 'Stop', session_id: 's', stop_hook_active: false }, undefined, { signal: AbortSignal.abort() })) as never);
    }
    return out;
  }

  it('keeps the observing Stop hook first and adds the goal hook after it', async () => {
    const { runner, fake } = goalRunner();
    runner.start();
    expect(stopHooks(fake)).toHaveLength(2);
    // Observer first: it reports the Stop and never blocks.
    expect(await stopHooks(fake)[0].hooks[0]({ hook_event_name: 'Stop', session_id: 's' }, undefined, { signal: AbortSignal.abort() })).toEqual({});
    await runner.stop();
  });

  it('blocks the stop without a report, passes after met, and passes after blocked', async () => {
    const a = goalRunner();
    a.runner.setGoal({ objective: 'o', criteria: 'c', version: V1 });
    a.runner.start();
    expect((await stop(a.fake)).some((o) => o.decision === 'block')).toBe(true);
    a.goal.report('met', 'evidence');
    expect((await stop(a.fake)).some((o) => o.decision === 'block')).toBe(false);
    expect(a.sent).toEqual([{ status: 'met', text: 'evidence', goalVersion: V1 }]);
    await a.runner.stop();

    const b = goalRunner();
    b.runner.setGoal({ objective: 'o', criteria: 'c', version: V1 });
    b.runner.start();
    expect((await stop(b.fake)).some((o) => o.decision === 'block')).toBe(true);
    b.goal.report('blocked', 'needs a key');
    expect((await stop(b.fake)).some((o) => o.decision === 'block')).toBe(false);
    expect(b.sent).toEqual([{ status: 'blocked', text: 'needs a key', goalVersion: V1 }]);
    await b.runner.stop();
  });

  it('lets the stop through at the bound and reports the stop limit', async () => {
    const { runner, fake, sent } = goalRunner({}, 2);
    runner.setGoal({ objective: 'o', criteria: '', version: V1 });
    runner.start();
    expect((await stop(fake)).some((o) => o.decision === 'block')).toBe(true);
    expect((await stop(fake)).some((o) => o.decision === 'block')).toBe(true);
    expect((await stop(fake)).some((o) => o.decision === 'block')).toBe(false);
    expect(sent.map((o) => o.status)).toEqual(['stop_limit']);
    await runner.stop();
  });

  it('a goal set after the query started is enforced, a cleared goal is not, and an edit replaces the criteria', async () => {
    const { runner, fake } = goalRunner();
    runner.start();
    expect((await stop(fake)).some((o) => o.decision === 'block')).toBe(false);
    runner.setGoal({ objective: 'o', criteria: 'first', version: V1 });
    const first = (await stop(fake)).find((o) => o.decision === 'block');
    expect(first?.reason).toContain('first');
    runner.setGoal({ objective: 'o', criteria: 'second', version: V2 });
    const second = (await stop(fake)).find((o) => o.decision === 'block');
    expect(second?.reason).toContain('second');
    expect(second?.reason).not.toContain('first');
    runner.setGoal(undefined);
    expect((await stop(fake)).some((o) => o.decision === 'block')).toBe(false);
    await runner.stop();
  });

  it('offers goal_report as an allowed in-process tool without changing the Hello tool list', async () => {
    const { runner, fake } = goalRunner();
    runner.start();
    const servers = fake.calls[0].options.mcpServers as Record<string, unknown>;
    expect(Object.keys(servers)).toEqual([GOAL_SERVER]);
    expect(await hooksOf(fake).PreToolUse[0].hooks[0]({ hook_event_name: 'PreToolUse', session_id: 's', tool_name: GOAL_TOOL, tool_use_id: 't' }, 't', { signal: AbortSignal.abort() })).toMatchObject({
      hookSpecificOutput: { permissionDecision: 'allow' },
    });
    expect(runner.allowedTools()).not.toContain(GOAL_TOOL);
    expect(runner.goalEnforced()).toBe(true);
    await runner.stop();
  });

  it('refuses goal_report from a sub-agent', async () => {
    const { runner, fake } = goalRunner();
    runner.start();
    const call = (agent?: string) =>
      hooksOf(fake).PreToolUse[0].hooks[0]({ hook_event_name: 'PreToolUse', session_id: 's', tool_name: GOAL_TOOL, tool_use_id: 't', ...(agent ? { agent_id: agent } : {}) }, 't', { signal: AbortSignal.abort() });
    expect(await call('sub-1')).toMatchObject({ hookSpecificOutput: { permissionDecision: 'deny' } });
    expect(await call()).toMatchObject({ hookSpecificOutput: { permissionDecision: 'allow' } });
    await runner.stop();
  });

  it('offers goal_propose to the main agent only (IMM-3060)', async () => {
    const { runner, fake } = goalRunner();
    runner.start();
    const call = (agent?: string) =>
      hooksOf(fake).PreToolUse[0].hooks[0]({ hook_event_name: 'PreToolUse', session_id: 's', tool_name: GOAL_PROPOSE_TOOL, tool_use_id: 't', ...(agent ? { agent_id: agent } : {}) }, 't', { signal: AbortSignal.abort() });
    expect(await call('sub-1')).toMatchObject({ hookSpecificOutput: { permissionDecision: 'deny', permissionDecisionReason: expect.stringContaining('propose') } });
    expect(await call()).toMatchObject({ hookSpecificOutput: { permissionDecision: 'allow' } });
    expect(runner.allowedTools()).not.toContain(GOAL_PROPOSE_TOOL);
    await runner.stop();
  });

  it('offers no goal_propose to an unattended session (IMM-3060)', async () => {
    const { runner, fake } = goalRunner({ unattended: true });
    runner.start();
    const r = await hooksOf(fake).PreToolUse[0].hooks[0]({ hook_event_name: 'PreToolUse', session_id: 's', tool_name: GOAL_PROPOSE_TOOL, tool_use_id: 't' }, 't', { signal: AbortSignal.abort() });
    expect(JSON.stringify(r)).not.toContain('"allow"');
    await runner.stop();
  });

  it('holds neither an unattended session nor one under a profile to a goal', async () => {
    for (const opts of [{ unattended: true }, { profile: 'coder', profilePrompt: 'P' }] as Partial<RunnerOptions>[]) {
      const { runner, fake } = goalRunner(opts);
      runner.setGoal({ objective: 'o', criteria: '', version: V1 });
      runner.start();
      expect(runner.goalEnforced()).toBe(false);
      expect(stopHooks(fake)).toHaveLength(1);
      expect(JSON.stringify(Object.keys((fake.calls[0].options.mcpServers as object | undefined) ?? {}))).not.toContain(GOAL_SERVER);
      await runner.stop();
    }
  });

  it('never blocks the stop of a turn a person interrupted, and blocks again for the next turn', async () => {
    const a = goalRunner();
    a.runner.setGoal({ objective: 'o', criteria: '', version: V1 });
    a.runner.start();
    a.runner.prompt('p1', 'go');
    await flush();
    a.fake.feed(assistantText('working'));
    await flush();
    expect((await stop(a.fake)).some((o) => o.decision === 'block')).toBe(true);
    await expect(a.runner.interruptTurn('turn-1')).resolves.toBe(true);
    expect((await stop(a.fake)).some((o) => o.decision === 'block')).toBe(false);
    // The interrupt was one stop's: the goal holds again afterwards.
    expect((await stop(a.fake)).some((o) => o.decision === 'block')).toBe(true);
    expect(a.sent).toEqual([]);
    await a.runner.stop();
  });

  it('never blocks a stop once the runner is stopping', async () => {
    const a = goalRunner();
    a.runner.setGoal({ objective: 'o', criteria: '', version: V1 });
    a.runner.start();
    expect((await stop(a.fake)).some((o) => o.decision === 'block')).toBe(true);
    const stopping = a.runner.stop();
    expect((await stop(a.fake)).some((o) => o.decision === 'block')).toBe(false);
    await stopping;
    expect(a.sent).toEqual([]);
  });

  it('a session built without a goal enforcer has one Stop hook and no goal tool', async () => {
    const { runner, fake } = makeRunner();
    runner.start();
    expect(stopHooks(fake)).toHaveLength(1);
    expect(runner.goalEnforced()).toBe(false);
    await runner.stop();
  });
});
