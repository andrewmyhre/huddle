import { describe, expect, it } from 'vitest';
import { create } from '@bufbuild/protobuf';
import {
  AGENTS_CANCELLED_REASON,
  AGENTS_LOST_REASON,
  AGENTS_TIMEOUT_REASON,
  AGENTS_UNREACHABLE_REASON,
  AGENTS_UNSUPPORTED_REASON,
  AGENTS_WAIT_MS,
  AgentsBroker,
  agentTools,
  type AgentsRequest,
} from './agents.js';
import { AgentInfoSchema, AgentsResultSchema } from './gen/huddle/harness/v1/harness_pb.js';
import { createDispatchServer, DispatchBroker } from './dispatch.js';

// IMM-3102: the server answers a stop_agent within 2 x its stop timeout
// (15s, defaultLabStopTimeout in server/): the harness must wait clearly
// longer. Mirrors TestAgentsHarnessWaitCoversTheStopBound in
// server/sessionagents_test.go, which compares the Go constants.
describe('AGENTS_WAIT_MS', () => {
  it('covers the server stop_agent bound with margin', () => {
    expect(AGENTS_WAIT_MS).toBeGreaterThan(2 * 15_000 + 10_000);
  });
});

async function peek<T>(p: Promise<T>): Promise<T | 'PENDING'> {
  await new Promise((r) => setImmediate(r));
  return Promise.race([p, Promise.resolve('PENDING' as const)]);
}

function rig(waitMs = 60_000) {
  const sent: AgentsRequest[] = [];
  const live = { value: true };
  let n = 0;
  const broker = new AgentsBroker(
    (req) => {
      if (live.value) sent.push(req);
      return live.value;
    },
    () => `a${++n}`,
    waitMs,
  );
  broker.setSupported(true);
  return { broker, sent, live };
}

const info = (over: Record<string, unknown> = {}) =>
  create(AgentInfoSchema, { sessionId: 'c1', title: 'reviewer', state: 'running', startedUnixMs: 1780000000000n, elapsedMs: 75_000n, background: true, ...over });

describe('AgentsBroker (IMM-3097)', () => {
  it('list sends list_agents_requested and renders each child on a line', async () => {
    const { broker, sent } = rig();
    const p = broker.list();
    expect(sent.map((r) => r.case)).toEqual(['listAgentsRequested']);
    expect(sent[0].value.requestId).toBe('a1');
    expect(broker.resolve(create(AgentsResultSchema, { requestId: 'a1', agents: [info(), info({ sessionId: 'c2', state: 'finished', background: false, branch: 'huddle/c2', head: 'abc' })] }))).toBe(true);
    const out = await p;
    expect(out.ok).toBe(true);
    const text = out.ok ? out.text : '';
    expect(text.split('\n')).toHaveLength(2);
    expect(text).toContain('session c1, "reviewer", running, background');
    expect(text).toContain('elapsed 1m15s');
    expect(text).toContain('session c2, "reviewer", finished, blocking');
    expect(text).toContain('branch huddle/c2 at abc');
    expect(broker.size()).toBe(0);
  });

  it('list says so when there are none', async () => {
    const { broker } = rig();
    const p = broker.list();
    broker.resolve(create(AgentsResultSchema, { requestId: 'a1' }));
    await expect(p).resolves.toEqual({ ok: true, text: 'You have not dispatched any sub-agents.' });
  });

  it('read sends the session id and returns the state and text, saying when it was cut', async () => {
    const { broker, sent } = rig();
    const p = broker.read('c1');
    expect(sent[0].case).toBe('readAgentRequested');
    expect(sent[0].case === 'readAgentRequested' && sent[0].value.sessionId).toBe('c1');
    broker.resolve(create(AgentsResultSchema, { requestId: 'a1', text: 'the findings', truncated: true, agents: [info({ state: 'finished' })] }));
    const out = await p;
    expect(out.ok && out.text).toContain('finished');
    expect(out.ok && out.text).toContain('the findings');
    expect(out.ok && out.text).toContain('The text was cut');
  });

  it('stop sends stop_agent_requested and returns the server\'s word on it', async () => {
    const { broker, sent } = rig();
    const p = broker.stop('c1');
    expect(sent[0].case).toBe('stopAgentRequested');
    broker.resolve(create(AgentsResultSchema, { requestId: 'a1', text: 'the sub-agent was stopped.', agents: [info({ state: 'stopped' })] }));
    const out = await p;
    expect(out.ok && out.text).toContain('stopped');
    expect(out.ok && out.text).toContain('the sub-agent was stopped.');
  });

  it('a refusal is an error outcome carrying the server\'s words, not a throw', async () => {
    const { broker } = rig();
    const p = broker.read('someone-elses');
    broker.resolve(create(AgentsResultSchema, { requestId: 'a1', error: 'session "someone-elses" is not one of your sub-agents' }));
    await expect(p).resolves.toEqual({ ok: false, error: 'session "someone-elses" is not one of your sub-agents' });
  });

  it('fails cleanly, sending nothing, when the server did not advertise agent control', async () => {
    const { broker, sent } = rig();
    broker.setSupported(false);
    await expect(broker.list()).resolves.toEqual({ ok: false, error: AGENTS_UNSUPPORTED_REASON });
    await expect(broker.stop('c1')).resolves.toEqual({ ok: false, error: AGENTS_UNSUPPORTED_REASON });
    expect(sent).toEqual([]);
    expect(broker.size()).toBe(0);
  });

  it('fails when there is no live stream, and forgets the call', async () => {
    const { broker, live } = rig();
    live.value = false;
    await expect(broker.list()).resolves.toEqual({ ok: false, error: AGENTS_UNREACHABLE_REASON });
    expect(broker.size()).toBe(0);
  });

  it('an abort ends the call, and a late answer is dropped', async () => {
    const { broker } = rig();
    const ac = new AbortController();
    const p = broker.read('c1', ac.signal);
    ac.abort();
    await expect(p).resolves.toEqual({ ok: false, error: AGENTS_CANCELLED_REASON });
    expect(broker.resolve(create(AgentsResultSchema, { requestId: 'a1', text: 'late' }))).toBe(false);
  });

  it('an unanswered call times out, and failAll ends the rest', async () => {
    const { broker } = rig(10);
    await expect(broker.list()).resolves.toEqual({ ok: false, error: AGENTS_TIMEOUT_REASON });
    const slow = rig();
    const a = slow.broker.list();
    const b = slow.broker.read('c1');
    expect(await peek(a)).toBe('PENDING');
    slow.broker.failAll();
    await expect(a).resolves.toEqual({ ok: false, error: AGENTS_LOST_REASON });
    await expect(b).resolves.toEqual({ ok: false, error: AGENTS_LOST_REASON });
    expect(slow.broker.size()).toBe(0);
  });

  it('an answer to an unknown request id is dropped', () => {
    const { broker } = rig();
    expect(broker.resolve(create(AgentsResultSchema, { requestId: 'nope' }))).toBe(false);
  });
});

describe('the agent tools', () => {
  it('are list_agents, read_agent and stop_agent, and the huddle server offers them only given a broker', () => {
    const { broker } = rig();
    expect(agentTools(broker).map((t) => t.name)).toEqual(['list_agents', 'read_agent', 'stop_agent']);
    const names = (s: ReturnType<typeof createDispatchServer>) => Object.keys((s.instance as unknown as { _registeredTools: Record<string, unknown> })._registeredTools);
    const d = new DispatchBroker(() => true);
    expect(names(createDispatchServer(d, broker))).toEqual(['dispatch_agent', 'list_agents', 'read_agent', 'stop_agent']);
    expect(names(createDispatchServer(d))).toEqual(['dispatch_agent']);
  });

  it('dispatch_agent is annotated readOnlyHint so the CLI runs a turn\'s dispatch calls concurrently (IMM-3110)', () => {
    // The CLI runs a tool's calls in one turn together only when isConcurrencySafe
    // is true, which for an MCP tool is annotations.readOnlyHint. Without it three
    // dispatch_agent calls of one turn run one after another.
    const { broker } = rig();
    const reg = (createDispatchServer(new DispatchBroker(() => true), broker).instance as unknown as { _registeredTools: Record<string, { annotations?: { readOnlyHint?: boolean; destructiveHint?: boolean } }> })._registeredTools;
    expect(reg['dispatch_agent']?.annotations?.readOnlyHint).toBe(true);
    // list_agents and read_agent only read, so they are marked too.
    expect(reg['list_agents']?.annotations?.readOnlyHint).toBe(true);
    expect(reg['read_agent']?.annotations?.readOnlyHint).toBe(true);
    // stop_agent changes state: not read-only, and marked destructive.
    expect(reg['stop_agent']?.annotations?.readOnlyHint).toBeUndefined();
    expect(reg['stop_agent']?.annotations?.destructiveHint).toBe(true);
  });

  it('an error outcome is an isError tool result and an ok one is not', async () => {
    const { broker } = rig();
    const [list, read] = agentTools(broker) as unknown as Array<{ handler: (a: unknown, e: unknown) => Promise<unknown> }>;
    const ok = list.handler({}, {});
    broker.resolve(create(AgentsResultSchema, { requestId: 'a1' }));
    expect(await ok).toMatchObject({ content: [{ type: 'text' }] });
    expect(await ok).not.toHaveProperty('isError');
    const bad = read.handler({ session_id: 'x' }, {});
    broker.resolve(create(AgentsResultSchema, { requestId: 'a2', error: 'refused' }));
    expect(await bad).toEqual({ content: [{ type: 'text', text: 'refused' }], isError: true });
  });
});
