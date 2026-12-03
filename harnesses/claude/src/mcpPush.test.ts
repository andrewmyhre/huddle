// The McpServers push (IMM-2773): the broker's mutable set, the runner's
// setMcpServers on the live query, and the hub's frame, against a fake hub
// and a fake query. No SDK, CLI or network runs.

import { describe, expect, it, vi } from 'vitest';
import type { McpSdkServerConfigWithInstance, SDKMessage, SDKUserMessage } from '@anthropic-ai/claude-agent-sdk';
import { McpErrorKind, McpTier, type AgentEvent } from './gen/huddle/harness/v1/harness_pb.js';
import { countedTurnIds, FakeCli } from './cliStamp.js';
import { Mapper } from './mapper.js';
import { McpBroker, type McpSender } from './mcp.js';
import { InMemoryTransport } from '@modelcontextprotocol/sdk/inMemory.js';
import { Client } from '@modelcontextprotocol/sdk/client/index.js';
import { ToolListChangedNotificationSchema } from '@modelcontextprotocol/sdk/types.js';
import { create } from '@bufbuild/protobuf';
import { McpListToolsResultSchema } from './gen/huddle/harness/v1/harness_pb.js';
import { DispatchBroker } from './dispatch.js';
import { Runner, type QueryFn, type QueryHandle } from './runner.js';
import { helloCapabilities } from './wiring.js';

const flush = (): Promise<void> => new Promise((resolve) => setImmediate(resolve));
const entry = (name: string, tier: McpTier = McpTier.PROJECT) => ({ name, tier });

/** A fake hub: records what the broker sends, answers nothing. */
function fakeSender() {
  const sent = { lists: [] as string[], calls: [] as string[], cancels: [] as string[] };
  const sender: McpSender = {
    list: (r) => (sent.lists.push(r.requestId), true),
    call: (r) => (sent.calls.push(r.requestId), true),
    cancel: (id) => (sent.cancels.push(id), true),
  };
  return { sender, sent };
}

/** A fake query that records setMcpServers calls and lets a test settle them. */
function fakeQuery(opts: { setResult?: () => Promise<unknown> } = {}) {
  const queue: SDKMessage[] = [];
  const waiters: Array<(r: IteratorResult<SDKMessage>) => void> = [];
  let closed = false;
  const setMcp = vi.fn(async (_servers: Record<string, McpSdkServerConfigWithInstance>) => (opts.setResult ? opts.setResult() : { added: [], removed: [], errors: {} }));
  const handle: QueryHandle = {
    interrupt: vi.fn(async () => undefined),
    close: vi.fn(() => {
      closed = true;
      for (const w of waiters.splice(0)) w({ value: undefined, done: true });
    }),
    setMcpServers: setMcp,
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
  const feed = (m: Record<string, unknown>): void => {
    setImmediate(() => {
      for (const f of cli.frames(m)) {
        const w = waiters.shift();
        if (w) w({ value: f as SDKMessage, done: false });
        else queue.push(f as SDKMessage);
      }
    });
  };
  const calls: Array<Record<string, unknown>> = [];
  const prompts: string[] = [];
  const queryFn: QueryFn = ({ prompt, options }) => {
    void (async () => {
      for await (const m of prompt as AsyncIterable<SDKUserMessage>) {
        prompts.push(String(m.uuid));
        cli.send(m.uuid);
      }
    })();
    calls.push(options as unknown as Record<string, unknown>);
    return handle;
  };
  return { handle, setMcp, feed, calls, prompts, queryFn };
}

function setup(servers: string[], fq = fakeQuery(), onError: (e: unknown) => void = () => undefined) {
  const { sender, sent } = fakeSender();
  const broker = new McpBroker(servers, sender);
  const events: AgentEvent[] = [];
  const mapper = new Mapper({ model: 'm', provider: 'p', now: () => new Date(1_700_000_000_000), newTurnId: countedTurnIds() });
  const runner = new Runner(mapper, { cwd: '/work', model: 'm', askPermission: true, mcp: broker, dispatch: new DispatchBroker(() => true), onError }, (ev) => events.push(ev), fq.queryFn);
  runner.start();
  return { runner, broker, fq, sent, events };
}

const names = (r: Record<string, unknown>): string[] => Object.keys(r);

describe('McpBroker.setServers (IMM-2773)', () => {
  it('replaces the set, drops invalid and repeated names, and reports the difference', () => {
    const { sender } = fakeSender();
    const b = new McpBroker(['alpha', 'beta'], sender);
    const diff = b.setServers([entry('beta'), entry('gamma', McpTier.PERSONAL), entry('Bad Name'), entry('huddle'), entry('gamma')]);
    expect(b.servers).toEqual(['beta', 'gamma']);
    expect(diff).toEqual({ added: ['gamma'], removed: ['alpha'] });
    expect(b.has('alpha')).toBe(false);
    expect(b.owns('mcp__gamma__t')).toBe(true);
    expect(b.tierOf('gamma')).toBe(McpTier.PERSONAL);
    expect(b.tierOf('alpha')).toBeUndefined();
  });

  it('ends a removed server\'s pending request NOT_CONFIGURED and withdraws it, leaving the others', async () => {
    const { sender, sent } = fakeSender();
    const b = new McpBroker(['alpha', 'beta'], sender, undefined, undefined, 60_000);
    const gone = b.callTool('alpha', 't', {});
    const kept = b.callTool('beta', 't', {});
    expect(b.size()).toBe(2);
    b.setServers([entry('beta')]);
    const out = await gone;
    expect(out).toMatchObject({ ok: false, kind: McpErrorKind.NOT_CONFIGURED });
    expect(sent.cancels).toHaveLength(1);
    expect(b.size()).toBe(1);
    b.failAll();
    expect(await kept).toMatchObject({ ok: false, kind: McpErrorKind.INTERNAL });
  });

  it('refuses a call to a removed server at once', async () => {
    const { sender, sent } = fakeSender();
    const b = new McpBroker(['alpha'], sender);
    b.setServers([]);
    expect(await b.callTool('alpha', 't', {})).toMatchObject({ ok: false, kind: McpErrorKind.NOT_CONFIGURED });
    expect(sent.calls).toEqual([]);
  });
});

describe('Runner.setMcpServers (IMM-2773)', () => {
  it('adds a server to a running idle query, keeping dispatch and the existing instance', async () => {
    const { runner, fq } = setup(['alpha']);
    const first = fq.calls[0]!.mcpServers as Record<string, McpSdkServerConfigWithInstance>;
    runner.setMcpServers([entry('alpha'), entry('beta')]);
    await flush();
    expect(fq.setMcp).toHaveBeenCalledTimes(1);
    const sent = fq.setMcp.mock.calls[0]![0];
    expect(names(sent)).toEqual(['huddle', 'alpha', 'beta']);
    expect(sent.alpha).toBe(first.alpha);
    expect(sent.beta!.type).toBe('sdk');
  });

  it('removes a server from the running query, and removes them all with an empty list', async () => {
    const { runner, fq } = setup(['alpha', 'beta']);
    runner.setMcpServers([entry('beta')]);
    await flush();
    expect(names(fq.setMcp.mock.calls[0]![0])).toEqual(['huddle', 'beta']);
    runner.setMcpServers([]);
    await flush();
    expect(names(fq.setMcp.mock.calls[1]![0])).toEqual(['huddle']);
  });

  it('changes nothing for a list equal to the current one', async () => {
    const { runner, fq } = setup(['alpha', 'beta']);
    runner.setMcpServers([entry('beta'), entry('alpha')]);
    await flush();
    expect(fq.setMcp).not.toHaveBeenCalled();
  });

  it('queues a change while a turn runs and applies the newest list when it ends', async () => {
    const { runner, fq } = setup(['alpha']);
    runner.prompt('p1', 'hello');
    await flush();
    runner.setMcpServers([entry('alpha'), entry('beta')]);
    runner.setMcpServers([entry('alpha'), entry('gamma')]);
    await flush();
    expect(fq.setMcp).not.toHaveBeenCalled();
    fq.feed({ type: 'assistant', message: { role: 'assistant', content: [{ type: 'text', text: 'hi' }] } });
    fq.feed({ type: 'result', is_error: false, result: 'ok' });
    await flush();
    await flush();
    expect(fq.setMcp).toHaveBeenCalledTimes(1);
    expect(names(fq.setMcp.mock.calls[0]![0])).toEqual(['huddle', 'alpha', 'gamma']);
  });

  it('refuses a removed server\'s tool at once, even while a turn runs and the query still lists it', async () => {
    const { runner, broker, fq } = setup(['alpha']);
    runner.prompt('p1', 'hello');
    await flush();
    runner.setMcpServers([]);
    expect(broker.has('alpha')).toBe(false);
    const hooks = fq.calls[0]!.hooks as Record<string, Array<{ hooks: Array<(i: unknown, id: unknown, e: unknown) => Promise<unknown>> }>>;
    const out = (await hooks.PreToolUse![0]!.hooks[0]!(
      { hook_event_name: 'PreToolUse', session_id: 's', tool_name: 'mcp__alpha__t', tool_use_id: 'u', tool_input: {} },
      'u',
      { signal: AbortSignal.abort() },
    )) as { hookSpecificOutput: { permissionDecision: string } };
    expect(out.hookSpecificOutput.permissionDecision).toBe('deny');
    expect(fq.setMcp).not.toHaveBeenCalled();
  });

  it('keeps a project allow rule across a push, so a new server\'s tool needs only its own rule', async () => {
    const { runner, fq } = setup(['alpha']);
    runner.setProjectRules([{ toolName: 'mcp__alpha__t', ruleContent: '' }, { toolName: 'mcp__beta__t', ruleContent: '' }]);
    runner.setMcpServers([entry('alpha'), entry('beta')]);
    await flush();
    const hooks = fq.calls[0]!.hooks as Record<string, Array<{ hooks: Array<(i: unknown, id: unknown, e: unknown) => Promise<unknown>> }>>;
    const decide = async (tool: string): Promise<string> =>
      (
        (await hooks.PreToolUse![0]!.hooks[0]!({ hook_event_name: 'PreToolUse', session_id: 's', tool_name: tool, tool_use_id: 'u', tool_input: {} }, 'u', { signal: AbortSignal.abort() })) as {
          hookSpecificOutput: { permissionDecision: string };
        }
      ).hookSpecificOutput.permissionDecision;
    expect(await decide('mcp__alpha__t')).toBe('allow');
    expect(await decide('mcp__beta__t')).toBe('allow');
    expect(await decide('mcp__beta__other')).toBe('ask');
  });

  it('starts a later query with the pushed set', async () => {
    const { runner, fq } = setup(['alpha']);
    runner.setMcpServers([entry('beta')]);
    await flush();
    // A prompt of another output format replaces the idle query; the new one starts from the broker.
    runner.prompt('p2', 'x', { outputSchema: { type: 'object' } });
    await flush();
    await flush();
    expect(fq.calls.length).toBeGreaterThan(1);
    expect(names(fq.calls.at(-1)!.mcpServers as Record<string, McpSdkServerConfigWithInstance>)).toEqual(['huddle', 'beta']);
  });

  it('swaps one server for another of the same count', async () => {
    const { runner, fq } = setup(['alpha']);
    runner.setMcpServers([entry('beta')]);
    await flush();
    expect(fq.setMcp).toHaveBeenCalledTimes(1);
    expect(names(fq.setMcp.mock.calls[0]![0])).toEqual(['huddle', 'beta']);
  });

  it('reports a failed setMcpServers and a connect error by name only, then goes on', async () => {
    const errors: unknown[] = [];
    let n = 0;
    const fq = fakeQuery({ setResult: () => (n++ === 0 ? Promise.reject(new Error('boom')) : Promise.resolve({ added: [], removed: [], errors: { beta: 'secret detail' } })) });
    const { runner } = setup(['alpha'], fq, (e) => errors.push(e));
    runner.setMcpServers([entry('alpha'), entry('beta')]);
    await flush();
    runner.setMcpServers([entry('alpha'), entry('beta'), entry('gamma')]);
    await flush();
    expect(String(errors[0])).toContain('boom');
    expect(String(errors[1])).toContain('beta');
    expect(String(errors[1])).not.toContain('secret detail');
  });

  it('applies one call at a time and the newest list after it returns', async () => {
    let release: () => void = () => undefined;
    let n = 0;
    const fq = fakeQuery({ setResult: () => (n++ === 0 ? new Promise((r) => (release = () => r({ added: [], removed: [], errors: {} }))) : Promise.resolve({ added: [], removed: [], errors: {} })) });
    const { runner } = setup(['alpha'], fq);
    runner.setMcpServers([entry('alpha'), entry('beta')]);
    runner.setMcpServers([entry('alpha'), entry('beta'), entry('gamma')]);
    await flush();
    expect(fq.setMcp).toHaveBeenCalledTimes(1);
    release();
    await flush();
    await flush();
    expect(fq.setMcp).toHaveBeenCalledTimes(2);
    expect(names(fq.setMcp.mock.calls[1]![0])).toEqual(['huddle', 'alpha', 'beta', 'gamma']);
  });

  it('holds a prompt while setMcpServers is in flight, then sends it when the call returns', async () => {
    let release: () => void = () => undefined;
    const fq = fakeQuery({ setResult: () => new Promise((r) => (release = () => r({ added: [], removed: [], errors: {} }))) });
    const { runner } = setup(['alpha'], fq);
    runner.setMcpServers([entry('alpha'), entry('beta')]);
    runner.prompt('p1', 'hello');
    await flush();
    await flush();
    expect(fq.setMcp).toHaveBeenCalledTimes(1);
    expect(fq.prompts).toEqual([]);
    release();
    await flush();
    await flush();
    expect(fq.prompts).toHaveLength(1);
  });

  it('restores the previous servers when the call rejects, and retries at the next pump', async () => {
    const errors: unknown[] = [];
    let n = 0;
    const fq = fakeQuery({ setResult: () => (n++ === 0 ? Promise.reject(new Error('boom')) : Promise.resolve({ added: ['beta'], removed: [], errors: {} })) });
    const { runner } = setup(['alpha'], fq, (e) => errors.push(e));
    runner.setMcpServers([entry('alpha'), entry('beta')]);
    await flush();
    await flush();
    // No hot loop: one failed call, then nothing until something pumps.
    expect(fq.setMcp).toHaveBeenCalledTimes(1);
    runner.prompt('p1', 'hello');
    await flush();
    await flush();
    expect(fq.setMcp).toHaveBeenCalledTimes(2);
    expect(names(fq.setMcp.mock.calls[1]![0])).toEqual(['huddle', 'alpha', 'beta']);
    expect(fq.prompts).toHaveLength(1);
    expect(errors).toHaveLength(1);
  });

  it('drops a server that failed to connect from the record, so the next pump retries it', async () => {
    let n = 0;
    const fq = fakeQuery({ setResult: () => Promise.resolve(n++ === 0 ? { added: [], removed: [], errors: { beta: 'x' } } : { added: ['beta'], removed: [], errors: {} }) });
    const { runner } = setup(['alpha'], fq);
    runner.setMcpServers([entry('alpha'), entry('beta')]);
    await flush();
    await flush();
    expect(fq.setMcp).toHaveBeenCalledTimes(1);
    runner.prompt('p1', 'hello');
    await flush();
    await flush();
    expect(fq.setMcp).toHaveBeenCalledTimes(2);
    expect(names(fq.setMcp.mock.calls[1]![0])).toEqual(['huddle', 'alpha', 'beta']);
  });

  it('gives a launch with no servers one when a push names it', async () => {
    const { runner, fq } = setup([]);
    expect(names(fq.calls[0]!.mcpServers as Record<string, unknown>)).toEqual(['huddle']);
    runner.setMcpServers([entry('beta')]);
    await flush();
    expect(names(fq.setMcp.mock.calls[0]![0])).toEqual(['huddle', 'beta']);
  });

  it('does nothing for a session that does not hold calls, or has no broker', async () => {
    const fq = fakeQuery();
    const mapper = new Mapper({ model: 'm', provider: 'p', now: () => new Date(0), newTurnId: countedTurnIds() });
    const bare = new Runner(mapper, { cwd: '/work', model: 'm', askPermission: true }, () => undefined, fq.queryFn);
    bare.start();
    bare.setMcpServers([entry('beta')]);
    await flush();
    expect(fq.setMcp).not.toHaveBeenCalled();
    expect(bare.liveMcpServers()).toBe(false);
  });
});

describe('Runner.setMcpServers refreshes the tool list (IMM-2775)', () => {
  it('a push sends one list_changed from a server the query already has, and its next list asks the API again', async () => {
    const { runner, broker, fq, sent } = setup(['alpha', 'beta']);
    const servers = fq.calls[0]!.mcpServers as Record<string, McpSdkServerConfigWithInstance>;
    const [a, b] = InMemoryTransport.createLinkedPair();
    const client = new Client({ name: 'cli', version: '0' }, { capabilities: {} });
    let changed = 0;
    client.setNotificationHandler(ToolListChangedNotificationSchema, async () => {
      changed++;
    });
    await Promise.all([servers.alpha!.instance.connect(b), client.connect(a)]);
    const answer = async (n: number, tool: string): Promise<string[]> => {
      const p = client.listTools();
      await vi.waitFor(() => expect(sent.lists).toHaveLength(n));
      broker.resolveList(create(McpListToolsResultSchema, { requestId: sent.lists[n - 1]!, toolsJson: JSON.stringify([{ name: tool, inputSchema: { type: 'object' } }]) }));
      return (await p).tools.map((t) => t.name);
    };
    expect(await answer(1, 'old')).toEqual(['old']);
    runner.setMcpServers([entry('alpha'), entry('gamma')]);
    await new Promise((r) => setImmediate(r));
    expect(changed).toBe(1);
    expect(await answer(2, 'fresh')).toEqual(['fresh']);
    expect(changed).toBe(1);
  });
});

describe('the Hello and the wire (IMM-2773)', () => {
  it('advertises liveMcpServers only for an attended runner with a broker', () => {
    const { runner } = setup([]);
    expect(runner.liveMcpServers()).toBe(true);
    expect(helloCapabilities(runner).liveMcpServers).toBe(true);
    const fq = fakeQuery();
    const mapper = new Mapper({ model: 'm', provider: 'p', now: () => new Date(0), newTurnId: countedTurnIds() });
    const { sender } = fakeSender();
    const unattended = new Runner(mapper, { cwd: '/work', unattended: true, mcp: new McpBroker([], sender) }, () => undefined, fq.queryFn);
    expect(helloCapabilities(unattended).liveMcpServers).toBe(false);
  });
});
