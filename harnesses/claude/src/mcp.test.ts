import { afterEach, describe, expect, it, vi } from 'vitest';
import { Client } from '@modelcontextprotocol/sdk/client/index.js';
import { InMemoryTransport } from '@modelcontextprotocol/sdk/inMemory.js';
import { ToolListChangedNotificationSchema } from '@modelcontextprotocol/sdk/types.js';
import type { HookCallback, SDKMessage, SDKUserMessage } from '@anthropic-ai/claude-agent-sdk';
import { create } from '@bufbuild/protobuf';
import {
  McpCallToolResultSchema,
  McpErrorKind,
  McpListToolsResultSchema,
  type AgentEvent,
  type McpCallTool,
  type McpListTools,
  type PermissionRequested,
} from './gen/huddle/harness/v1/harness_pb.js';
import { readEnv, type Env } from './env.js';
import { countedTurnIds, FakeCli } from './cliStamp.js';
import { Mapper } from './mapper.js';
import {
  brokerFor,
  createMcpServer,
  createMcpServers,
  MCP_BAD_RESULT_REASON,
  MCP_CALL_TIMEOUT_MS,
  MCP_CANCELLED_REASON,
  MCP_LOST_REASON,
  MCP_SERVERS_ENV,
  MCP_TIMEOUT_REASON,
  MCP_TOOLS_ENV,
  MCP_UNREACHABLE_REASON,
  McpBroker,
  mcpErrorText,
  mcpServerOf,
  mcpToolNotSelectedText,
  mcpToolOf,
  parseMcpServers,
  parseMcpToolSelections,
  validMcpName,
  type McpSender,
} from './mcp.js';
import { DENY_REASON, MCP_NOT_CONFIGURED_REASON, MCP_TOOL_NOT_SELECTED_REASON, Runner, type QueryFn, type QueryHandle } from './runner.js';
import { AGENT_TOOLS } from './agents.js';
import { DISPATCH_TOOL, DispatchBroker } from './dispatch.js';
import { mcpHandlers, runnerOptions } from './wiring.js';

// A schema with features a zod round trip would rewrite or drop: $defs, $ref,
// a union and an unknown keyword. It must reach the CLI exactly as the remote sent it.
const REMOTE_SCHEMA = {
  type: 'object',
  properties: { account: { $ref: '#/$defs/account' }, limit: { anyOf: [{ type: 'integer', minimum: 1 }, { type: 'null' }] } },
  required: ['account'],
  additionalProperties: false,
  $defs: { account: { type: 'string', pattern: '^acct_' } },
  'x-vendor': { keep: true },
};
const REMOTE_TOOLS = [
  { name: 'list_accounts', description: 'List accounts', inputSchema: REMOTE_SCHEMA, annotations: { readOnlyHint: true } },
  { name: 'get_balance', inputSchema: { type: 'object', properties: {} } },
];

/** A fake hub: records what the harness sent and answers like the API does, by a script. */
class FakeHub {
  lists: McpListTools[] = [];
  calls: McpCallTool[] = [];
  cancels: string[] = [];
  live = true;
  broker!: McpBroker;
  /** What the next list answers: tools or an error kind. Undefined stays silent. */
  listAnswer: { tools: unknown[] } | { kind: McpErrorKind; error: string } | undefined = { tools: REMOTE_TOOLS };
  callAnswer:
    | { content: unknown[]; isError?: boolean; structured?: unknown }
    | { kind: McpErrorKind; error: string }
    | { raw: { contentJson: string; structuredContentJson?: string } }
    | undefined = { content: [{ type: 'text', text: 'ok' }] };

  sender: McpSender = {
    list: (req) => {
      if (!this.live) return false;
      this.lists.push(req);
      const a = this.listAnswer;
      if (a) {
        queueMicrotask(() =>
          this.broker.resolveList(
            create(McpListToolsResultSchema, 'tools' in a ? { requestId: req.requestId, toolsJson: JSON.stringify(a.tools) } : { requestId: req.requestId, error: a.error, errorKind: a.kind }),
          ),
        );
      }
      return true;
    },
    call: (req) => {
      if (!this.live) return false;
      this.calls.push(req);
      const a = this.callAnswer;
      if (a) {
        queueMicrotask(() => {
          let msg;
          if ('content' in a) msg = { requestId: req.requestId, contentJson: JSON.stringify(a.content), isError: a.isError ?? false, structuredContentJson: a.structured === undefined ? '' : JSON.stringify(a.structured) };
          else if ('raw' in a) msg = { requestId: req.requestId, contentJson: a.raw.contentJson, structuredContentJson: a.raw.structuredContentJson ?? '' };
          else msg = { requestId: req.requestId, error: a.error, errorKind: a.kind };
          this.broker.resolveCall(create(McpCallToolResultSchema, msg));
        });
      }
      return true;
    },
    cancel: (id) => {
      this.cancels.push(id);
      return true;
    },
  };

  make(servers: string[], log: (m: string) => void = () => undefined, timeoutMs?: number, selections?: ReadonlyMap<string, readonly string[]>): McpBroker {
    let n = 0;
    this.broker = new McpBroker(servers, this.sender, log, () => `r${++n}`, timeoutMs, selections);
    return this.broker;
  }
}

/** A client wired to the in-process server over an in-memory transport, as the CLI is. */
async function clientFor(server: ReturnType<typeof createMcpServer>): Promise<Client> {
  const [a, b] = InMemoryTransport.createLinkedPair();
  const client = new Client({ name: 'cli', version: '0' }, { capabilities: {} });
  await Promise.all([server.instance.connect(b), client.connect(a)]);
  return client;
}

afterEach(() => {
  vi.useRealTimers();
});

describe('MCP server names (IMM-2676)', () => {
  it('accepts the server\'s name rule and nothing else', () => {
    for (const ok of ['a', 'monarch', 'my_server', 'a1', 'a_1_b', 'abcdefghijklmnopqrst']) expect(validMcpName(ok), ok).toBe(true);
    // 21 characters, uppercase, a leading digit or underscore, a double or trailing underscore, a dash, and the harness's own server.
    for (const bad of ['abcdefghijklmnopqrstu', 'Monarch', '1a', '_a', 'a__b', 'a_', 'my-server', '', 'a b', 'huddle']) expect(validMcpName(bad), bad).toBe(false);
  });

  it('parses the env, skipping invalid and repeated names by name only', () => {
    const skipped: string[] = [];
    expect(parseMcpServers(' monarch, ,bad-name,monarch,huddle,two_words ', (n) => skipped.push(n))).toEqual(['monarch', 'two_words']);
    expect(skipped).toEqual(['bad-name', 'huddle']);
    expect(parseMcpServers(undefined)).toEqual([]);
    expect(parseMcpServers('')).toEqual([]);
  });

  it('reads the server out of an mcp__ tool name', () => {
    expect(mcpServerOf('mcp__monarch__list_accounts')).toBe('monarch');
    expect(mcpServerOf('mcp__a_1__tool__with__dunder')).toBe('a_1');
    for (const not of ['Read', 'mcp__', 'mcp__monarch', 'mcp__monarch__', 'mcp____x', 'xmcp__a__b', undefined, 7]) expect(mcpServerOf(not), String(not)).toBeUndefined();
  });
});

describe('McpBroker and the in-process server (IMM-2676)', () => {
  it('runs a fake server\'s tool end to end: list, then call, then the result', async () => {
    const hub = new FakeHub();
    hub.callAnswer = { content: [{ type: 'text', text: '3 accounts' }], isError: false, structured: { n: 3 } };
    const broker = hub.make(['monarch']);
    const client = await clientFor(createMcpServer(broker, 'monarch'));

    const listed = await client.listTools();
    expect(hub.lists).toEqual([expect.objectContaining({ server: 'monarch', requestId: 'r1' })]);
    expect(listed.tools.map((t) => t.name)).toEqual(['list_accounts', 'get_balance']);
    // The remote schema, byte for byte as parsed JSON: no zod round trip.
    expect(listed.tools[0].inputSchema).toEqual(REMOTE_SCHEMA);
    expect(listed.tools[0].description).toBe('List accounts');
    expect(listed.tools[0].annotations).toEqual({ readOnlyHint: true });

    const res = await client.callTool({ name: 'list_accounts', arguments: { account: 'acct_1', limit: null } });
    expect(hub.calls).toEqual([expect.objectContaining({ server: 'monarch', tool: 'list_accounts', argumentsJson: '{"account":"acct_1","limit":null}' })]);
    expect(res.content).toEqual([{ type: 'text', text: '3 accounts' }]);
    expect(res.structuredContent).toEqual({ n: 3 });
    expect(res.isError).toBeUndefined();
    expect(broker.size()).toBe(0);
  });

  it('passes a tool that ran and failed through as isError with its own content', async () => {
    const hub = new FakeHub();
    hub.callAnswer = { content: [{ type: 'text', text: 'no such account' }], isError: true };
    const client = await clientFor(createMcpServer(hub.make(['monarch']), 'monarch'));
    const res = await client.callTool({ name: 'get_balance', arguments: {} });
    expect(res.isError).toBe(true);
    expect(res.content).toEqual([{ type: 'text', text: 'no such account' }]);
  });

  it('sends an empty arguments_json when the call has no arguments', async () => {
    const hub = new FakeHub();
    const client = await clientFor(createMcpServer(hub.make(['monarch']), 'monarch'));
    await client.callTool({ name: 'get_balance' });
    expect(hub.calls[0].argumentsJson).toBe('');
  });

  it('keeps the list once it succeeded and asks again after a failure', async () => {
    const hub = new FakeHub();
    const logs: string[] = [];
    const broker = hub.make(['monarch'], (l) => logs.push(l));
    const client = await clientFor(createMcpServer(broker, 'monarch'));
    // A list failure is survivable: no tools, no throw, the reason logged by kind only.
    hub.listAnswer = { kind: McpErrorKind.UNREACHABLE, error: 'the MCP server "monarch" could not be reached' };
    expect((await client.listTools()).tools).toEqual([]);
    expect(logs).toHaveLength(1);
    expect(logs[0]).toContain('monarch');
    expect(logs[0]).toContain('UNREACHABLE');
    expect(logs[0]).not.toContain('could not be reached');
    // The next query asks again and gets the tools.
    hub.listAnswer = { tools: REMOTE_TOOLS };
    expect((await client.listTools()).tools).toHaveLength(2);
    expect(hub.lists).toHaveLength(2);
    // A third is served from memory.
    expect((await client.listTools()).tools).toHaveLength(2);
    expect(hub.lists).toHaveLength(2);
  });

  it('answers no tools when the hub has no live stream, without throwing', async () => {
    const hub = new FakeHub();
    hub.live = false;
    const logs: string[] = [];
    const client = await clientFor(createMcpServer(hub.make(['monarch'], (l) => logs.push(l)), 'monarch'));
    expect((await client.listTools()).tools).toEqual([]);
    expect(logs[0]).toContain('UNREACHABLE');
  });

  it.each([
    [McpErrorKind.NEEDS_AUTH, 'the monarch server needs reconnecting in project settings'],
    [McpErrorKind.NOT_CONFIGURED, 'the monarch server is not configured for this project, or is turned off'],
    [McpErrorKind.UNREACHABLE, 'the monarch server could not be reached'],
    [McpErrorKind.TIMEOUT, 'the monarch server did not answer in time'],
    [McpErrorKind.TOO_LARGE, 'the monarch server answered with more than the size limit'],
    [McpErrorKind.CANCELLED, MCP_CANCELLED_REASON],
    [McpErrorKind.INTERNAL, 'the MCP server "monarch" refused the request: bad params'],
    [McpErrorKind.UNSPECIFIED, 'the MCP server "monarch" refused the request: bad params'],
  ])('maps error kind %s to a tool error the model can read', async (errorKind, text) => {
    const hub = new FakeHub();
    hub.callAnswer = { kind: errorKind, error: 'the MCP server "monarch" refused the request: bad params' };
    const client = await clientFor(createMcpServer(hub.make(['monarch']), 'monarch'));
    const res = await client.callTool({ name: 'get_balance', arguments: {} });
    expect(res.isError).toBe(true);
    expect(res.content).toEqual([{ type: 'text', text }]);
  });

  it('says only the fact for an INTERNAL error with no words of its own', () => {
    expect(mcpErrorText('monarch', McpErrorKind.INTERNAL, '')).toBe('the monarch server returned an error');
  });

  it('turns an unreadable result into an error, not a throw', async () => {
    const hub = new FakeHub();
    hub.callAnswer = { raw: { contentJson: 'not json' } };
    const client = await clientFor(createMcpServer(hub.make(['monarch']), 'monarch'));
    const res = await client.callTool({ name: 'get_balance', arguments: {} });
    expect(res).toMatchObject({ isError: true, content: [{ type: 'text', text: MCP_BAD_RESULT_REASON }] });
    hub.callAnswer = { raw: { contentJson: '{"not":"an array"}' } };
    expect(await client.callTool({ name: 'get_balance', arguments: {} })).toMatchObject({ isError: true });
  });

  it('sends McpCancel when the call is aborted, and settles it at once', async () => {
    const hub = new FakeHub();
    hub.callAnswer = undefined; // the server never answers
    const broker = hub.make(['monarch']);
    const client = await clientFor(createMcpServer(broker, 'monarch'));
    const ac = new AbortController();
    const p = client.callTool({ name: 'get_balance', arguments: {} }, undefined, { signal: ac.signal });
    await vi.waitFor(() => expect(hub.calls).toHaveLength(1));
    expect(broker.size()).toBe(1);
    ac.abort();
    await expect(p).rejects.toBeDefined();
    await vi.waitFor(() => expect(hub.cancels).toEqual([hub.calls[0].requestId]));
    expect(broker.size()).toBe(0);
  });

  it('cancels at the broker: an abort sends McpCancel once and a late answer is dropped', async () => {
    const hub = new FakeHub();
    hub.callAnswer = undefined;
    const broker = hub.make(['monarch']);
    const ac = new AbortController();
    const p = broker.callTool('monarch', 'get_balance', {}, ac.signal);
    ac.abort();
    expect(await p).toEqual({ ok: false, kind: McpErrorKind.CANCELLED, error: MCP_CANCELLED_REASON });
    expect(hub.cancels).toEqual(['r1']);
    expect(broker.resolveCall(create(McpCallToolResultSchema, { requestId: 'r1', contentJson: '[]' }))).toBe(false);
    // Already aborted: nothing is sent at all.
    expect(await broker.callTool('monarch', 'x', {}, ac.signal)).toMatchObject({ ok: false, kind: McpErrorKind.CANCELLED });
    expect(hub.calls).toHaveLength(1);
  });

  it('cancelAll withdraws every pending request, and failAll sends nothing', async () => {
    const hub = new FakeHub();
    hub.callAnswer = undefined;
    const broker = hub.make(['monarch']);
    const a = broker.callTool('monarch', 'a', {});
    const b = broker.callTool('monarch', 'b', {});
    broker.cancelAll();
    expect(await a).toMatchObject({ kind: McpErrorKind.CANCELLED });
    expect(await b).toMatchObject({ kind: McpErrorKind.CANCELLED });
    expect(hub.cancels).toEqual(['r1', 'r2']);
    const c = broker.callTool('monarch', 'c', {});
    broker.failAll();
    expect(await c).toEqual({ ok: false, kind: McpErrorKind.INTERNAL, error: MCP_LOST_REASON });
    expect(hub.cancels).toEqual(['r1', 'r2']);
    expect(broker.size()).toBe(0);
  });

  it('times out a lost reply a little after the server\'s own 60s deadline, and withdraws the request', async () => {
    expect(MCP_CALL_TIMEOUT_MS).toBeGreaterThan(60_000);
    expect(MCP_CALL_TIMEOUT_MS).toBeLessThanOrEqual(90_000);
    vi.useFakeTimers();
    const hub = new FakeHub();
    hub.callAnswer = undefined;
    const broker = hub.make(['monarch'], undefined, MCP_CALL_TIMEOUT_MS);
    let outcome: unknown;
    void broker.callTool('monarch', 'get_balance', {}).then((o) => (outcome = o));
    await vi.advanceTimersByTimeAsync(MCP_CALL_TIMEOUT_MS - 1);
    expect(broker.size()).toBe(1);
    expect(outcome).toBeUndefined();
    await vi.advanceTimersByTimeAsync(1);
    expect(outcome).toEqual({ ok: false, kind: McpErrorKind.TIMEOUT, error: MCP_TIMEOUT_REASON });
    expect(hub.cancels).toEqual(['r1']);
    expect(broker.size()).toBe(0);
  });

  it('stops the timer when the answer comes, so a settled call is not failed later', async () => {
    vi.useFakeTimers();
    const hub = new FakeHub();
    const broker = hub.make(['monarch'], undefined, 1000);
    const p = broker.callTool('monarch', 'get_balance', {});
    await vi.advanceTimersByTimeAsync(10);
    expect(await p).toMatchObject({ ok: true });
    await vi.advanceTimersByTimeAsync(5000);
    expect(hub.cancels).toEqual([]);
  });

  it('fails a call at once when the request cannot be sent', async () => {
    const hub = new FakeHub();
    hub.live = false;
    const broker = hub.make(['monarch']);
    expect(await broker.callTool('monarch', 'x', {})).toEqual({ ok: false, kind: McpErrorKind.UNREACHABLE, error: MCP_UNREACHABLE_REASON });
    expect(broker.size()).toBe(0);
  });

  it('never sends for a server this launch did not configure', async () => {
    const hub = new FakeHub();
    const broker = hub.make(['monarch']);
    expect(await broker.callTool('other', 'x', {})).toMatchObject({ ok: false, kind: McpErrorKind.NOT_CONFIGURED });
    expect(await broker.listTools('other')).toMatchObject({ ok: false, kind: McpErrorKind.NOT_CONFIGURED });
    expect(hub.calls).toEqual([]);
    expect(hub.lists).toEqual([]);
  });

  it('ignores an answer of the wrong kind or an unknown id', async () => {
    const hub = new FakeHub();
    hub.callAnswer = undefined;
    const broker = hub.make(['monarch']);
    void broker.callTool('monarch', 'x', {});
    // A list answer with a call's id does not settle the call.
    expect(broker.resolveList(create(McpListToolsResultSchema, { requestId: 'r1', toolsJson: '[]' }))).toBe(false);
    expect(broker.resolveCall(create(McpCallToolResultSchema, { requestId: 'nope', contentJson: '[]' }))).toBe(false);
    expect(broker.size()).toBe(1);
    broker.failAll();
  });

  it('registers one server per configured name, and the wiring settles requests', async () => {
    const hub = new FakeHub();
    const broker = hub.make(['monarch', 'two_words']);
    expect(Object.keys(createMcpServers(broker))).toEqual(['monarch', 'two_words']);
    expect(createMcpServers(broker).monarch).toMatchObject({ type: 'sdk', name: 'monarch' });
    const handlers = mcpHandlers(broker);
    hub.callAnswer = undefined;
    const p = broker.callTool('monarch', 'x', {});
    handlers.onMcpCallToolResult(create(McpCallToolResultSchema, { requestId: 'r1', contentJson: '[{"type":"text","text":"hi"}]' }));
    expect(await p).toEqual({ ok: true, content: [{ type: 'text', text: 'hi' }], isError: false });
    const l = broker.listTools('monarch');
    handlers.onMcpListToolsResult(create(McpListToolsResultSchema, { requestId: 'r2', toolsJson: '[{"name":"t"},{"nameless":1}]' }));
    expect(await l).toEqual({ ok: true, tools: [{ name: 't' }] });
  });
});

// ---- the runner: allowlist, asking, unattended, sub-agents ----

type HookRecord = Record<string, Array<{ matcher?: string; hooks: HookCallback[] }>>;
type CanUse = (toolName: string, input: Record<string, unknown>, options: Record<string, unknown>) => Promise<unknown>;

function fakeQuery() {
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
  const cli = new FakeCli({});
  const calls: Array<{ options: Record<string, unknown> }> = [];
  const queryFn: QueryFn = ({ prompt, options }) => {
    void (async () => {
      for await (const m of prompt as AsyncIterable<SDKUserMessage>) cli.send(m.uuid);
    })();
    calls.push({ options: options as unknown as Record<string, unknown> });
    return query;
  };
  return { calls, queryFn };
}

const base: Env = { HUDDLE_HUB_ADDR: 'localhost:9090', HUDDLE_HUB_TOKEN: 'hub-token-0123456789', HUDDLE_LAUNCH_ID: 'launch-1' };

/** A runner built the way main.ts builds it: from env, through readEnv and runnerOptions. */
function runnerFromEnv(env: Env, answers = new FakeHub()) {
  const config = readEnv({ ...base, ...env });
  const fake = fakeQuery();
  const events: AgentEvent[] = [];
  const mapper = new Mapper({ model: 'test-model', provider: 'test-provider', now: () => new Date(1_700_000_000_000), newTurnId: countedTurnIds() });
  const mcp = config.mcpServers.length > 0 && !config.unattended ? answers.make(config.mcpServers, undefined, undefined, config.mcpToolSelections) : undefined;
  const dispatch = new DispatchBroker(() => true);
  const runner = new Runner(mapper, runnerOptions(config, { env: {}, onError: () => undefined, dispatch, mcp }), (ev) => events.push(ev), fake.queryFn);
  runner.start();
  return { runner, fake, events, config, mcp };
}

const ASKING: Env = { HUDDLE_ASK_PERMISSION: '1', [MCP_SERVERS_ENV]: 'monarch, two_words' };
const flush = (): Promise<void> => new Promise((resolve) => setImmediate(resolve));
// What a promise settled to within 50 ms, or 'held', so a call that never settles fails an assertion and not the test's timeout.
const settled = <T,>(p: Promise<T>): Promise<T | 'held'> => Promise.race([p, new Promise<'held'>((resolve) => setTimeout(() => resolve('held'), 50))]);

async function preToolUse(fake: ReturnType<typeof fakeQuery>, name: string, agentId?: string) {
  const input: Record<string, unknown> = { hook_event_name: 'PreToolUse', session_id: 's', tool_name: name, tool_use_id: 'u1', tool_input: {} };
  if (agentId) input.agent_id = agentId;
  const hooks = (fake.calls[0].options as { hooks?: HookRecord }).hooks!;
  return hooks.PreToolUse[0].hooks[0](input as never, 'u1', { signal: AbortSignal.abort() });
}

const decision = (out: unknown): string => (out as { hookSpecificOutput: { permissionDecision: string } }).hookSpecificOutput.permissionDecision;
const reasonOf = (out: unknown): string => (out as { hookSpecificOutput: { permissionDecisionReason: string } }).hookSpecificOutput.permissionDecisionReason;

describe('the runner and MCP servers (IMM-2676)', () => {
  it('registers an in-process server per configured name, beside dispatch', () => {
    const { fake, config } = runnerFromEnv({ ...ASKING });
    expect(config.mcpServers).toEqual(['monarch', 'two_words']);
    const servers = fake.calls[0].options.mcpServers as Record<string, { type: string }>;
    expect(Object.keys(servers)).toEqual(['huddle', 'monarch', 'two_words']);
    expect(servers.monarch.type).toBe('sdk');
  });

  it('asks the person for a configured server\'s tool, in the main agent and in a sub-agent', async () => {
    const { fake } = runnerFromEnv({ ...ASKING });
    expect(decision(await preToolUse(fake, 'mcp__monarch__list_accounts'))).toBe('ask');
    expect(decision(await preToolUse(fake, 'mcp__two_words__x', 'sub-1'))).toBe('ask');
    // Not on the auto-allow list: Hello does not advertise it.
    const { runner } = runnerFromEnv({ ...ASKING });
    expect(runner.allowedTools()).not.toContain('mcp__monarch__list_accounts');
    expect(runner.allowedTools().some((t) => t.startsWith('mcp__') && t !== DISPATCH_TOOL && !AGENT_TOOLS.includes(t))).toBe(false);
  });

  it('denies an unconfigured mcp__x__y, even where other tools are asked', async () => {
    const { fake, events } = runnerFromEnv({ ...ASKING });
    for (const name of ['mcp__x__y', 'mcp__monarch2__list', 'mcp__huddle__report', 'mcp__claude_ai_Gmail__get_message', 'mcp__monarch']) {
      const out = await preToolUse(fake, name);
      expect(decision(out), name).toBe('deny');
      expect(reasonOf(out), name).toBe(MCP_NOT_CONFIGURED_REASON);
    }
    expect(decision(await preToolUse(fake, 'mcp__x__y', 'sub-1'))).toBe('deny');
    expect(events.filter((e) => e.kind.case === 'permissionRequested')).toEqual([]);
    // A tool that is not mcp__ is still asked, as before.
    expect(decision(await preToolUse(fake, 'Bash'))).toBe('ask');
  });

  it('denies an unconfigured mcp__x__y when no server is configured at all', async () => {
    const { fake } = runnerFromEnv({ HUDDLE_ASK_PERMISSION: '1' });
    expect(decision(await preToolUse(fake, 'mcp__x__y'))).toBe('deny');
    expect(Object.keys(fake.calls[0].options.mcpServers as object)).toEqual(['huddle']);
  });

  it('keeps the dispatch tool allowed', async () => {
    const { fake } = runnerFromEnv({ ...ASKING });
    expect(decision(await preToolUse(fake, DISPATCH_TOOL))).toBe('allow');
  });

  it('holds a configured tool for a person through canUseTool, with the tool\'s own name', async () => {
    const { fake, events } = runnerFromEnv({ ...ASKING });
    const canUse = fake.calls[0].options.canUseTool as unknown as CanUse;
    const p = canUse('mcp__monarch__list_accounts', { account: 'a' }, { signal: new AbortController().signal, toolUseID: 'u9', suggestions: [] });
    const raced = await Promise.race([p, new Promise((r) => setTimeout(() => r('held'), 50))]);
    expect(raced).toBe('held');
    const asked = events.filter((e) => e.kind.case === 'permissionRequested');
    expect(asked).toHaveLength(1);
    expect((asked[0].kind.value as PermissionRequested).toolName).toBe('mcp__monarch__list_accounts');
    expect((asked[0].kind.value as PermissionRequested).toolCallId).toBe('u9');
  });

  it('denies an unconfigured tool in canUseTool without asking', async () => {
    const { fake, events } = runnerFromEnv({ ...ASKING });
    const canUse = fake.calls[0].options.canUseTool as unknown as CanUse;
    const out = await settled(canUse('mcp__x__y', {}, { signal: new AbortController().signal, toolUseID: 'u9', suggestions: [] }));
    expect(out).toEqual({ behavior: 'deny', message: MCP_NOT_CONFIGURED_REASON });
    expect(events.filter((e) => e.kind.case === 'permissionRequested')).toEqual([]);
  });

  it('lets a stored per-tool rule allow exactly that MCP tool, and nothing else (IMM-2678)', async () => {
    const { fake, runner } = runnerFromEnv({ ...ASKING });
    runner.setProjectRules([{ toolName: 'mcp__monarch__list_accounts', ruleContent: '' }]);
    expect(decision(await preToolUse(fake, 'mcp__monarch__list_accounts'))).toBe('allow');
    expect(decision(await preToolUse(fake, 'mcp__monarch__list_accounts', 'sub-1'))).toBe('allow');
    // Another tool of the same server, a same-named tool of another server, and a prefix of the name are still asked.
    expect(decision(await preToolUse(fake, 'mcp__monarch__delete_account'))).toBe('ask');
    expect(decision(await preToolUse(fake, 'mcp__two_words__list_accounts'))).toBe('ask');
    expect(decision(await preToolUse(fake, 'mcp__monarch__list_account'))).toBe('ask');
    expect(decision(await preToolUse(fake, 'mcp__monarch__list_accounts_all'))).toBe('ask');
    // The rule never reaches the allowlist, so a session that has no rule asks.
    expect(runner.allowedTools()).not.toContain('mcp__monarch__list_accounts');
  });

  it('never reads a wildcard or whole-server rule as covering an MCP tool (IMM-2678)', async () => {
    const { fake, runner } = runnerFromEnv({ ...ASKING });
    runner.setProjectRules([
      { toolName: 'mcp__monarch__*', ruleContent: '' },
      { toolName: 'mcp__monarch', ruleContent: '' },
      { toolName: 'mcp__monarch__', ruleContent: '' },
      { toolName: 'mcp__*', ruleContent: '' },
      { toolName: 'mcp__monarch__list_accounts', ruleContent: '*' },
    ]);
    expect(decision(await preToolUse(fake, 'mcp__monarch__list_accounts'))).toBe('ask');
  });

  it('denies a stored rule for a server this launch did not configure (IMM-2678)', async () => {
    const { fake, runner } = runnerFromEnv({ ...ASKING });
    runner.setProjectRules([{ toolName: 'mcp__gone__list', ruleContent: '' }]);
    expect(decision(await preToolUse(fake, 'mcp__gone__list'))).toBe('deny');
  });

  it('offers no MCP server to a session that does not hold calls for a person', async () => {
    const { fake } = runnerFromEnv({ [MCP_SERVERS_ENV]: 'monarch' });
    expect(Object.keys(fake.calls[0].options.mcpServers as object)).toEqual(['huddle']);
    const out = await preToolUse(fake, 'mcp__monarch__list_accounts');
    expect(decision(out)).toBe('deny');
    expect(reasonOf(out)).toBe(DENY_REASON);
  });

  it('gives an unattended session no MCP server and does no MCP work', async () => {
    const hub = new FakeHub();
    const { fake, config, mcp, runner } = runnerFromEnv({ ...ASKING, HUDDLE_UNATTENDED: '1' }, hub);
    expect(config.mcpServers).toEqual([]);
    expect(config.ignoredMcpServers).toEqual([]);
    expect(mcp).toBeUndefined();
    expect(fake.calls[0].options.mcpServers).toBeUndefined();
    expect(fake.calls[0].options.strictMcpConfig).toBe(true);
    expect(decision(await preToolUse(fake, 'mcp__monarch__list_accounts'))).toBe('deny');
    expect(runner.holdsCalls()).toBe(false);
    expect(hub.lists).toEqual([]);
    expect(hub.calls).toEqual([]);
  });

  it('drops an MCP broker handed to an unattended runner by mistake', () => {
    const config = readEnv({ ...base, HUDDLE_UNATTENDED: '1', [MCP_SERVERS_ENV]: 'monarch' });
    const hub = new FakeHub();
    const broker = hub.make(['monarch']);
    expect(runnerOptions(config, { env: {}, onError: () => undefined, mcp: broker }).mcp).toBeUndefined();
    const attended = readEnv({ ...base, [MCP_SERVERS_ENV]: 'monarch' });
    expect(runnerOptions(attended, { env: {}, onError: () => undefined, mcp: broker }).mcp).toBe(broker);
  });

  it('gives a dispatched child the same servers: its launch carries the same env', async () => {
    // A child is a harness of its own (docs/design/subagent-pods.md): it reads
    // the env the server gave it, a worktree id among it, so it registers the
    // same servers and applies the same rules.
    const parent = runnerFromEnv({ ...ASKING });
    const child = runnerFromEnv({ ...ASKING, HUDDLE_WORKTREE_ID: 'child-1' });
    expect(child.config.worktreeId).toBe('child-1');
    expect(child.config.mcpServers).toEqual(parent.config.mcpServers);
    expect(Object.keys(child.fake.calls[0].options.mcpServers as object)).toEqual(Object.keys(parent.fake.calls[0].options.mcpServers as object));
    expect(decision(await preToolUse(child.fake, 'mcp__monarch__list_accounts'))).toBe('ask');
    expect(decision(await preToolUse(child.fake, 'mcp__x__y'))).toBe('deny');
  });

  it('fails pending MCP requests when the session stops', async () => {
    const hub = new FakeHub();
    hub.callAnswer = undefined;
    const { runner, mcp } = runnerFromEnv({ ...ASKING }, hub);
    const p = mcp!.callTool('monarch', 'x', {});
    await flush();
    await runner.stop();
    expect(await settled(p)).toEqual({ ok: false, kind: McpErrorKind.INTERNAL, error: MCP_LOST_REASON });
    expect(mcp!.size()).toBe(0);
  });
});

describe('readEnv and MCP (IMM-2676)', () => {
  it('reads the names and reports the invalid ones by name', () => {
    const c = readEnv({ ...base, [MCP_SERVERS_ENV]: 'monarch,Bad Name,huddle' });
    expect(c.mcpServers).toEqual(['monarch']);
    expect(c.ignoredMcpServers).toEqual(['Bad Name', 'huddle']);
  });

  it('is empty when unset', () => {
    expect(readEnv(base).mcpServers).toEqual([]);
  });
});

describe('tools/list_changed on a push (IMM-2775)', () => {
  const OLD = [{ name: 'old_tool', inputSchema: { type: 'object', properties: {} } }];
  const NEW = [{ name: 'new_tool', inputSchema: { type: 'object', properties: {} } }];

  async function listening(hub: FakeHub, name = 'monarch') {
    const server = createMcpServer(hub.broker, name);
    const [a, b] = InMemoryTransport.createLinkedPair();
    const client = new Client({ name: 'cli', version: '0' }, { capabilities: {} });
    let changed = 0;
    client.setNotificationHandler(ToolListChangedNotificationSchema, async () => {
      changed++;
    });
    await Promise.all([server.instance.connect(b), client.connect(a)]);
    return { client, changed: () => changed };
  }

  it('advertises tools.listChanged', async () => {
    const hub = new FakeHub();
    hub.make(['monarch']);
    const { client } = await listening(hub);
    expect(client.getServerCapabilities()?.tools?.listChanged).toBe(true);
  });

  it('a push drops the cache, sends one list_changed, and the next tools/list returns the new set', async () => {
    const hub = new FakeHub();
    hub.listAnswer = { tools: OLD };
    hub.make(['monarch']);
    const { client, changed } = await listening(hub);
    expect((await client.listTools()).tools.map((t) => t.name)).toEqual(['old_tool']);
    // Cached: a second list does not ask the API again, and the answer changing is not seen.
    hub.listAnswer = { tools: NEW };
    expect((await client.listTools()).tools.map((t) => t.name)).toEqual(['old_tool']);
    expect(hub.lists).toHaveLength(1);
    expect(changed()).toBe(0);

    expect(hub.broker.refreshTools()).toBe(1);
    await new Promise((r) => setImmediate(r));
    expect(changed()).toBe(1);
    expect((await client.listTools()).tools.map((t) => t.name)).toEqual(['new_tool']);
    expect(hub.lists).toHaveLength(2);
    expect(changed()).toBe(1);
  });

  it('does not cache a list that was in flight across a push', async () => {
    const hub = new FakeHub();
    hub.listAnswer = undefined; // the API stays silent until the test answers
    hub.make(['monarch']);
    const { client } = await listening(hub);
    const first = client.listTools();
    await vi.waitFor(() => expect(hub.lists).toHaveLength(1));
    hub.broker.refreshTools();
    hub.broker.resolveList(create(McpListToolsResultSchema, { requestId: hub.lists[0]!.requestId, toolsJson: JSON.stringify(OLD) }));
    expect((await first).tools.map((t) => t.name)).toEqual(['old_tool']);
    hub.listAnswer = { tools: NEW };
    expect((await client.listTools()).tools.map((t) => t.name)).toEqual(['new_tool']);
  });

  it('skips a removed server and survives one that is not connected', async () => {
    const hub = new FakeHub();
    const broker = hub.make(['alpha', 'beta']);
    const rejected: unknown[] = [];
    const onRej = (e: unknown): number => rejected.push(e);
    process.on('unhandledRejection', onRej);
    createMcpServer(broker, 'alpha'); // never connected: sending fails, and is swallowed
    const { client, changed } = await listening(hub, 'beta');
    expect(broker.refreshTools()).toBe(2);
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));
    process.off('unhandledRejection', onRej);
    expect(rejected).toEqual([]);
    // The unconnected server's rejected send did not stop the connected one being told.
    expect(changed()).toBe(1);
    void client;
    broker.setServers([{ name: 'beta', tier: 0 }]);
    expect(broker.refreshTools()).toBe(1);
    await new Promise((r) => setImmediate(r));
    expect(changed()).toBe(2);
  });

  it('a server removed and re-added before the query applies it still gets the refresh', async () => {
    const hub = new FakeHub();
    hub.listAnswer = { tools: OLD };
    const broker = hub.make(['monarch']);
    const { client, changed } = await listening(hub);
    await client.listTools();
    broker.setServers([]);
    expect(broker.refreshTools()).toBe(0);
    broker.setServers([{ name: 'monarch', tier: 0 }]);
    hub.listAnswer = { tools: NEW };
    expect(broker.refreshTools()).toBe(1);
    await new Promise((r) => setImmediate(r));
    expect(changed()).toBe(1);
    expect((await client.listTools()).tools.map((t) => t.name)).toEqual(['new_tool']);
  });
});

// ---- which of a server's tools the project's sessions load (IMM-2870) ----

describe('HUDDLE_MCP_TOOLS (IMM-2870)', () => {
  it('reads each restricted server\'s tools, distinct and in order', () => {
    const sel = parseMcpToolSelections(JSON.stringify({ monarch: ['b', 'a', 'b'], two_words: ['x'] }));
    expect([...sel.entries()]).toEqual([
      ['monarch', ['b', 'a']],
      ['two_words', ['x']],
    ]);
  });

  it('is empty when unset or empty', () => {
    expect(parseMcpToolSelections(undefined).size).toBe(0);
    expect(parseMcpToolSelections('').size).toBe(0);
  });

  it('skips and reports what it cannot read, entry by entry, never failing', () => {
    const skipped: string[] = [];
    const raw = JSON.stringify({ ok: ['a'], 'Bad Name': ['a'], huddle: ['a'], notarray: 'a', empty: [], blanks: ['', 3, null] });
    const sel = parseMcpToolSelections(raw, (n) => skipped.push(n));
    expect([...sel.keys()]).toEqual(['ok']);
    expect(skipped).toEqual(['Bad Name', 'huddle', 'notarray', 'empty', 'blanks']);
    for (const bad of ['{nope', '[]', '"x"', 'null', '7']) {
      const s2: string[] = [];
      expect(parseMcpToolSelections(bad, (n) => s2.push(n)).size, bad).toBe(0);
      expect(s2, bad).toEqual(['']);
    }
  });

  it('names the tool part of an mcp__ name, which may hold a double underscore', () => {
    expect(mcpToolOf('mcp__monarch__list_accounts')).toBe('list_accounts');
    expect(mcpToolOf('mcp__monarch__a__b')).toBe('a__b');
    expect(mcpToolOf('Bash')).toBeUndefined();
    expect(mcpToolOf('mcp__monarch')).toBeUndefined();
    expect(mcpToolOf(undefined)).toBeUndefined();
  });

  it('the launch\'s broker is built with the selections readEnv found', () => {
    const config = readEnv({ ...base, [MCP_SERVERS_ENV]: 'monarch', [MCP_TOOLS_ENV]: JSON.stringify({ monarch: ['list_accounts'] }) });
    const broker = brokerFor(config, new FakeHub().sender);
    expect(broker.toolSelected('monarch', 'list_accounts')).toBe(true);
    expect(broker.toolSelected('monarch', 'get_balance')).toBe(false);
    expect(brokerFor(readEnv({ ...base, [MCP_SERVERS_ENV]: 'monarch' }), new FakeHub().sender).toolSelected('monarch', 'get_balance')).toBe(true);
  });

  it('readEnv carries the selections, and none for an unattended session', () => {
    const env = { ...base, [MCP_SERVERS_ENV]: 'monarch', [MCP_TOOLS_ENV]: JSON.stringify({ monarch: ['list_accounts'] }) };
    expect(readEnv(env).mcpToolSelections.get('monarch')).toEqual(['list_accounts']);
    expect(readEnv({ ...env, HUDDLE_UNATTENDED: '1' }).mcpToolSelections.size).toBe(0);
    const bad = readEnv({ ...base, [MCP_TOOLS_ENV]: '{nope' });
    expect(bad.ignoredMcpToolSelections).toEqual(['']);
    expect(readEnv(base).mcpToolSelections.size).toBe(0);
  });
});

describe('the in-process server offers only the selected tools (IMM-2870)', () => {
  const only = (names: string[]) => new Map([['monarch', names]]);

  it('lists the selected tools only, in the server\'s order, and leaves the others\' schemas untouched', async () => {
    const hub = new FakeHub();
    const client = await clientFor(createMcpServer(hub.make(['monarch', 'two_words'], undefined, undefined, only(['get_balance', 'list_accounts'])), 'monarch'));
    const listed = await client.listTools();
    expect(listed.tools.map((t) => t.name)).toEqual(['list_accounts', 'get_balance']);
    expect(listed.tools[0].inputSchema).toEqual(REMOTE_SCHEMA);
    // A server with no entry offers everything.
    const other = await clientFor(createMcpServer(hub.broker, 'two_words'));
    expect((await other.listTools()).tools).toHaveLength(2);
  });

  it('a selected name the server does not list offers nothing, and a tool it adds later stays out', async () => {
    const hub = new FakeHub();
    const client = await clientFor(createMcpServer(hub.make(['monarch'], undefined, undefined, only(['gone'])), 'monarch'));
    expect((await client.listTools()).tools).toEqual([]);
    hub.listAnswer = { tools: [...REMOTE_TOOLS, { name: 'brand_new', inputSchema: { type: 'object' } }] };
    const again = await clientFor(createMcpServer(hub.broker, 'monarch'));
    expect((await again.listTools()).tools.map((t) => t.name)).not.toContain('brand_new');
  });

  it('refuses a call to an unselected tool without sending anything to the API', async () => {
    const hub = new FakeHub();
    const client = await clientFor(createMcpServer(hub.make(['monarch'], undefined, undefined, only(['list_accounts'])), 'monarch'));
    const res = await client.callTool({ name: 'get_balance', arguments: {} });
    expect(res.isError).toBe(true);
    expect(res.content).toEqual([{ type: 'text', text: mcpToolNotSelectedText('monarch', 'get_balance') }]);
    expect(hub.calls).toEqual([]);
    expect(hub.broker.size()).toBe(0);
    // The selected one goes through.
    const ok = await client.callTool({ name: 'list_accounts', arguments: { account: 'acct_1' } });
    expect(ok.isError).toBeUndefined();
    expect(hub.calls).toHaveLength(1);
  });

  it('the cut is made before the cache, so a refresh does not widen it', async () => {
    const hub = new FakeHub();
    const broker = hub.make(['monarch'], undefined, undefined, only(['get_balance']));
    const client = await clientFor(createMcpServer(broker, 'monarch'));
    expect((await client.listTools()).tools.map((t) => t.name)).toEqual(['get_balance']);
    expect((await client.listTools()).tools.map((t) => t.name)).toEqual(['get_balance']);
    expect(hub.lists).toHaveLength(1);
    broker.refreshTools();
    expect((await client.listTools()).tools.map((t) => t.name)).toEqual(['get_balance']);
  });
});

describe('the runner denies an unselected tool like an unknown one (IMM-2870)', () => {
  const SELECTING: Env = { ...ASKING, [MCP_TOOLS_ENV]: JSON.stringify({ monarch: ['list_accounts'] }) };

  it('denies an unselected tool of a configured server, in the main agent and a sub-agent, and asks for a selected one', async () => {
    const { fake, events } = runnerFromEnv({ ...SELECTING });
    for (const agent of [undefined, 'sub-1']) {
      const out = await preToolUse(fake, 'mcp__monarch__get_balance', agent);
      expect(decision(out)).toBe('deny');
      expect(reasonOf(out)).toBe(MCP_TOOL_NOT_SELECTED_REASON);
    }
    expect(decision(await preToolUse(fake, 'mcp__monarch__list_accounts'))).toBe('ask');
    // A server with no entry is untouched, and an unconfigured one still says so.
    expect(decision(await preToolUse(fake, 'mcp__two_words__anything'))).toBe('ask');
    expect(reasonOf(await preToolUse(fake, 'mcp__x__y'))).toBe(MCP_NOT_CONFIGURED_REASON);
    expect(events.filter((e) => e.kind.case === 'permissionRequested')).toEqual([]);
  });

  it('denies it in canUseTool too, where the SDK asks anyway', async () => {
    const { fake } = runnerFromEnv({ ...SELECTING });
    const canUse = (fake.calls[0].options as unknown as { canUseTool: CanUse }).canUseTool;
    const opts = { signal: new AbortController().signal, toolUseID: 'u2' };
    const denied = (await canUse('mcp__monarch__get_balance', {}, opts)) as { behavior: string; message: string };
    expect(denied.behavior).toBe('deny');
    expect(denied.message).toBe(MCP_TOOL_NOT_SELECTED_REASON);
  });
});
