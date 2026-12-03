import { describe, expect, it, vi } from 'vitest';
import type { HookCallback, SDKMessage, SDKUserMessage } from '@anthropic-ai/claude-agent-sdk';
import { create } from '@bufbuild/protobuf';
import { countedTurnIds, FakeCli } from './cliStamp.js';
import { DispatchBroker, DISPATCH_TOOL, runDispatchTool } from './dispatch.js';
import { readEnv, type Env } from './env.js';
import { DispatchRequestedSchema } from './gen/huddle/harness/v1/harness_pb.js';
import { Mapper } from './mapper.js';
import { McpBroker, type McpSender } from './mcp.js';
import { McpTier } from './gen/huddle/harness/v1/harness_pb.js';
import { parseProfile, parseProfileTools, PROFILE_ENV, PROFILE_PROMPT_ENV, PROFILE_TOOLS_ENV, profileOf } from './profile.js';
import { ALLOWED_TOOLS, Runner, type QueryFn, type QueryHandle } from './runner.js';
import { runnerOptions } from './wiring.js';

// IMM-2883: the coder launch profile, from HUDDLE_PROFILE to the SDK's query options.

const base: Env = { HUDDLE_HUB_ADDR: 'localhost:9090', HUDDLE_HUB_TOKEN: 'hub-token-0123456789', HUDDLE_LAUNCH_ID: 'launch-1' };

type Hooks = Record<string, Array<{ hooks: HookCallback[] }>>;

function fakeQuery() {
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
        next: (): Promise<IteratorResult<SDKMessage>> => (closed ? Promise.resolve({ value: undefined, done: true }) : new Promise((resolve) => waiters.push(resolve))),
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

/** A runner built the way main.ts builds it: readEnv, then runnerOptions. */
function runnerFromEnv(env: Env) {
  const config = readEnv({ ...base, ...env });
  const fake = fakeQuery();
  const mapper = new Mapper({ model: 'm', provider: 'p', now: () => new Date(1_700_000_000_000), newTurnId: countedTurnIds() });
  const dispatch = new DispatchBroker(() => true);
  const runner = new Runner(mapper, runnerOptions(config, { env: {}, onError: () => undefined, dispatch }), () => undefined, fake.queryFn);
  runner.start();
  return { runner, config, options: fake.calls[0].options, fake };
}

async function pre(fake: ReturnType<typeof fakeQuery>, name: string) {
  const hooks = fake.calls[0].options.hooks as Hooks;
  return hooks.PreToolUse[0].hooks[0]({ hook_event_name: 'PreToolUse', session_id: 's', tool_name: name, tool_use_id: 'u1', tool_input: {} } as never, 'u1', { signal: AbortSignal.abort() });
}

const decision = (out: unknown): string => (out as { hookSpecificOutput: { permissionDecision: string } }).hookSpecificOutput.permissionDecision;

const SIX = 'Read,Edit,Write,Bash,Grep,Glob';
const PROMPT = 'You are a reviewer. Say what is wrong.';

describe('profile parsing', () => {
  it.each([[undefined], [''], ['  ']])('reads %j as no profile', (raw) => {
    expect(parseProfile(raw)).toBeUndefined();
  });

  it('accepts any name: the server resolved it', () => {
    expect(parseProfile(' reviewer ')).toBe('reviewer');
    expect(parseProfile('turbo')).toBe('turbo');
  });

  it('reads the tool list: unset is the default, empty is none, names are trimmed and distinct', () => {
    expect(parseProfileTools(undefined)).toBeUndefined();
    expect(parseProfileTools('')).toEqual([]);
    expect(parseProfileTools(' Read, Bash ,,Read')).toEqual(['Read', 'Bash']);
  });

  it('builds no profile without a name', () => {
    expect(profileOf(undefined, ['Read'], 'x')).toBeUndefined();
    expect(profileOf('', ['Read'], 'x')).toBeUndefined();
    expect(profileOf('r', undefined, undefined)).toEqual({ tools: undefined, systemPrompt: '' });
  });
});

describe('HUDDLE_PROFILE in readEnv', () => {
  it('leaves the profile, tools and prompt undefined by default, and ignores them without a name', () => {
    expect(readEnv({ ...base })).toMatchObject({ profile: undefined, profileTools: undefined, profilePrompt: undefined });
    expect(readEnv({ ...base, [PROFILE_TOOLS_ENV]: 'Read', [PROFILE_PROMPT_ENV]: 'x' })).toMatchObject({ profile: undefined, profileTools: undefined, profilePrompt: undefined });
  });

  it('reads the name, tools and prompt the server resolved', () => {
    expect(readEnv({ ...base, [PROFILE_ENV]: 'coder', [PROFILE_TOOLS_ENV]: SIX, [PROFILE_PROMPT_ENV]: PROMPT })).toMatchObject({
      profile: 'coder',
      profileTools: ['Read', 'Edit', 'Write', 'Bash', 'Grep', 'Glob'],
      profilePrompt: PROMPT,
    });
    expect(readEnv({ ...base, [PROFILE_ENV]: 'coder' })).toMatchObject({ profileTools: undefined, profilePrompt: undefined });
    expect(readEnv({ ...base, [PROFILE_ENV]: 'coder', [PROFILE_TOOLS_ENV]: '' }).profileTools).toEqual([]);
  });

  it('drops the MCP servers a profile launch was told about', () => {
    const config = readEnv({ ...base, [PROFILE_ENV]: 'coder', HUDDLE_MCP_SERVERS: 'monarch', HUDDLE_MCP_TOOLS: 'monarch=get_balance' });
    expect(config.mcpServers).toEqual([]);
    expect(config.mcpToolSelections.size).toBe(0);
    expect(readEnv({ ...base, HUDDLE_MCP_SERVERS: 'monarch' }).mcpServers).toEqual(['monarch']);
  });
});

describe('a profile in the SDK query options', () => {
  const coder: Env = { [PROFILE_ENV]: 'coder', [PROFILE_TOOLS_ENV]: SIX, [PROFILE_PROMPT_ENV]: PROMPT, HUDDLE_ASK_PERMISSION: '1' };

  it('offers the listed tools and no others, and replaces the system prompt with the profile\'s', () => {
    const { options } = runnerFromEnv(coder);
    expect(options.tools).toEqual(['Read', 'Edit', 'Write', 'Bash', 'Grep', 'Glob']);
    expect(options.systemPrompt).toBe(PROMPT);
    expect(options.skills).toEqual([]);
    expect(options.strictMcpConfig).toBe(true);
  });

  it('puts the project instructions after the profile prompt, never in a claude_code preset', () => {
    const { options } = runnerFromEnv({ ...coder, HUDDLE_AGENT_INSTRUCTIONS: 'Reply in French.' });
    expect(options.systemPrompt).toBe(`${PROMPT}\n\nReply in French.`);
  });

  it('a profile with no prompt keeps the default prompt and its appended instructions', () => {
    const { options } = runnerFromEnv({ [PROFILE_ENV]: 'r', HUDDLE_ASK_PERMISSION: '1', HUDDLE_AGENT_INSTRUCTIONS: 'Reply in French.' });
    expect(options.systemPrompt).toEqual({ type: 'preset', preset: 'claude_code', append: 'Reply in French.' });
  });

  it('a profile with no tools list leaves the tool set at the default, and an empty list offers none; mcp__ names are dropped', () => {
    expect(runnerFromEnv({ [PROFILE_ENV]: 'r', HUDDLE_ASK_PERMISSION: '1' }).options.tools).toBeUndefined();
    expect(runnerFromEnv({ [PROFILE_ENV]: 'r', [PROFILE_TOOLS_ENV]: '', HUDDLE_ASK_PERMISSION: '1' }).options.tools).toEqual([]);
    expect(runnerFromEnv({ [PROFILE_ENV]: 'r', [PROFILE_TOOLS_ENV]: 'Read,mcp__monarch__list', HUDDLE_ASK_PERMISSION: '1' }).options.tools).toEqual(['Read']);
  });

  it('registers no MCP server: no dispatch_agent, no project server', () => {
    const { options, runner } = runnerFromEnv({ ...coder, HUDDLE_MCP_SERVERS: 'monarch' });
    expect(options.mcpServers).toBeUndefined();
    expect(runner.allowedTools()).not.toContain(DISPATCH_TOOL);
    expect(options.disallowedTools).toContain(DISPATCH_TOOL);
    // Also when the profile lists no tools: it still gets no dispatch_agent.
    expect(runnerFromEnv({ [PROFILE_ENV]: 'r', HUDDLE_ASK_PERMISSION: '1' }).runner.allowedTools()).not.toContain(DISPATCH_TOOL);
  });

  it('narrows the no-prompt allowlist to Read, and removes the rest of the default set from the model', async () => {
    const { runner, options, fake } = runnerFromEnv(coder);
    expect(runner.allowedTools()).toEqual(['Read']);
    for (const name of ALLOWED_TOOLS.filter((t) => t !== 'Read')) {
      expect(options.disallowedTools, name).toContain(name);
    }
    expect(decision(await pre(fake, 'Read'))).toBe('allow');
    expect(decision(await pre(fake, 'mcp__huddle__dispatch_agent'))).toBe('deny');
    expect(decision(await pre(fake, 'mcp__monarch__list_accounts'))).toBe('deny');
  });

  it('a default launch is unchanged: no tools list, no replaced prompt, dispatch offered', () => {
    const { options, runner } = runnerFromEnv({ HUDDLE_ASK_PERMISSION: '1' });
    expect(options.tools).toBeUndefined();
    expect(options.systemPrompt).toBeUndefined();
    expect(options.skills).toBeUndefined();
    expect(Object.keys(options.mcpServers as object)).toEqual(['huddle']);
    expect(runner.allowedTools()).toContain(DISPATCH_TOOL);
  });

  it('an unattended profile launch keeps the unattended rule: no tools at all', () => {
    const { options, runner } = runnerFromEnv({ ...coder, HUDDLE_UNATTENDED: '1' });
    expect(options.tools).toEqual([]);
    expect(runner.allowedTools()).toEqual([]);
  });
});

describe('a runner handed an MCP broker under a profile (IMM-2883)', () => {
  const sender: McpSender = { list: () => true, call: () => true, cancel: () => true };

  it('wiring hands a coder runner no broker, and the profile on', () => {
    const broker = new McpBroker(['alpha'], sender);
    const coder = runnerOptions(readEnv({ ...base, [PROFILE_ENV]: 'coder' }), { env: {}, onError: () => undefined, mcp: broker });
    expect(coder.mcp).toBeUndefined();
    expect(coder.profile).toBe('coder');
    const plain = runnerOptions(readEnv({ ...base, HUDDLE_MCP_SERVERS: 'alpha' }), { env: {}, onError: () => undefined, mcp: broker });
    expect(plain.mcp).toBe(broker);
    expect(plain.profile).toBeUndefined();
  });

  function withBroker(profile: string | undefined) {
    const fake = fakeQuery();
    const setMcp = vi.fn(async () => ({ added: [], removed: [], errors: {} }));
    const queryFn: QueryFn = (args) => {
      const handle = fake.queryFn(args) as QueryHandle & { setMcpServers?: unknown };
      handle.setMcpServers = setMcp;
      return handle;
    };
    const broker = new McpBroker(['alpha'], sender);
    const mapper = new Mapper({ model: 'm', provider: 'p', now: () => new Date(1_700_000_000_000), newTurnId: countedTurnIds() });
    const runner = new Runner(mapper, { cwd: '/work', askPermission: true, mcp: broker, dispatch: new DispatchBroker(() => true), profile }, () => undefined, queryFn);
    runner.start();
    return { runner, broker, setMcp, options: fake.calls[0].options };
  }

  it('starts no MCP server, and ignores a push of servers', async () => {
    const { runner, broker, setMcp, options } = withBroker('coder');
    expect(options.mcpServers).toBeUndefined();
    // A prompt pumps the queue, which would reconcile the live query with the broker.
    runner.prompt('p1', 'hello');
    await new Promise((resolve) => setImmediate(resolve));
    expect(setMcp).not.toHaveBeenCalled();
    runner.setMcpServers([{ name: 'beta', tier: McpTier.PROJECT }]);
    await new Promise((resolve) => setImmediate(resolve));
    expect(setMcp).not.toHaveBeenCalled();
    expect(broker.servers).toEqual(['alpha']);
  });

  it('without a profile the same runner starts the server and applies a push', async () => {
    const { runner, broker, setMcp, options } = withBroker(undefined);
    expect(Object.keys(options.mcpServers as object)).toEqual(['huddle', 'alpha']);
    runner.setMcpServers([{ name: 'beta', tier: McpTier.PROJECT }]);
    await new Promise((resolve) => setImmediate(resolve));
    expect(setMcp).toHaveBeenCalled();
    expect(broker.servers).toEqual(['beta']);
  });
});

describe('dispatch_agent with a profile', () => {
  it('sends the profile on the wire', async () => {
    const sent: Array<{ profile: string }> = [];
    const broker = new DispatchBroker((req) => {
      sent.push({ profile: req.profile });
      return true;
    });
    void broker.dispatch({ prompt: 'do it', profile: ' coder ' }, 't1');
    expect(sent).toEqual([{ profile: 'coder' }]);
    broker.failAll();
  });

  it('sends a model, a provider and the profile together', () => {
    const sent: Array<{ model: string; provider: string; profile: string }> = [];
    const broker = new DispatchBroker((req) => {
      sent.push({ model: req.model, provider: req.provider, profile: req.profile });
      return true;
    });
    void broker.dispatch({ prompt: 'do it', model: 'qwen38-27b-general', provider: 'local', profile: 'coder' }, 't1');
    expect(sent).toEqual([{ model: 'qwen38-27b-general', provider: 'local', profile: 'coder' }]);
    broker.failAll();
  });

  it('passes model, provider and profile from the tool input', async () => {
    const sent: Array<{ model: string; provider: string; profile: string }> = [];
    const broker = new DispatchBroker((req) => {
      sent.push({ model: req.model, provider: req.provider, profile: req.profile });
      return true;
    });
    const call = runDispatchTool(broker, { prompt: 'do it', model: 'm', provider: 'p', profile: 'coder' }, undefined);
    expect(sent).toEqual([{ model: 'm', provider: 'p', profile: 'coder' }]);
    broker.failAll();
    await call;
  });

  it('sends an empty profile for the default launch', () => {
    const sent: string[] = [];
    const broker = new DispatchBroker((req) => {
      sent.push(req.profile);
      return true;
    });
    void broker.dispatch({ prompt: 'do it' }, 't1');
    expect(sent).toEqual(['']);
    broker.failAll();
  });

  it('sends any profile name to the server, which resolves it (no client-side name check)', async () => {
    const sent: string[] = [];
    const broker = new DispatchBroker((req) => {
      sent.push(req.profile);
      return true;
    });
    const call = runDispatchTool(broker, { prompt: 'do it', profile: 'turbo' }, undefined);
    expect(sent).toEqual(['turbo']);
    broker.failAll();
    await call;
  });

  it('the request message carries a profile field', () => {
    expect(create(DispatchRequestedSchema, { profile: 'coder' }).profile).toBe('coder');
  });
});
