import { describe, expect, it } from 'vitest';
import { readEnv, type Env } from './env.js';
import { Mapper } from './mapper.js';
import { Runner } from './runner.js';
import { DISPATCH_TOOL, DispatchBroker } from './dispatch.js';
import { create } from '@bufbuild/protobuf';
import { DispatchResultSchema, PromptAttachmentSchema, PromptSchema } from './gen/huddle/harness/v1/harness_pb.js';
import { dispatchHandlers, helloCapabilities, promptHandler, runnerOptions, skillHandlers } from './wiring.js';
import { SkillBroker } from './skills.js';
import { SkillBundleSchema } from './gen/huddle/harness/v1/harness_pb.js';

const base: Env = {
  HUDDLE_HUB_ADDR: 'localhost:9090',
  HUDDLE_HUB_TOKEN: 'hub-token-0123456789',
  HUDDLE_LAUNCH_ID: 'launch-1',
};

// The runner main.ts builds from env, never started: nothing reaches the
// SDK.
function runnerFor(env: Env): Runner {
  const config = readEnv({ ...base, ...env });
  const mapper = new Mapper({ model: 'test-model', provider: 'test-provider' });
  return new Runner(mapper, runnerOptions(config, { env: {}, onError: () => undefined }), () => undefined);
}

describe('wiring (IMM-2566)', () => {
  it('hands the provider to the runner, so a local one runs without tool search (IMM-2788)', () => {
    const config = readEnv({ ...base, HUDDLE_PROVIDER: 'openai_compatible' });
    expect(runnerOptions(config, { env: {}, onError: () => undefined }).provider).toBe('openai_compatible');
    expect(runnerFor({ HUDDLE_PROVIDER: 'openai_compatible' }).allowedTools()).not.toContain('ToolSearch');
    expect(runnerFor({}).allowedTools()).toContain('ToolSearch');
  });

  it('HUDDLE_TOOL_SEARCH=off reaches the runner and drops ToolSearch for the anthropic provider (IMM-2835)', () => {
    expect(readEnv({ ...base, HUDDLE_TOOL_SEARCH: 'off' }).toolSearchOff).toBe(true);
    expect(readEnv(base).toolSearchOff).toBe(false);
    expect(readEnv({ ...base, HUDDLE_TOOL_SEARCH: 'on' }).toolSearchOff).toBe(false);
    expect(runnerFor({ HUDDLE_PROVIDER: 'anthropic', HUDDLE_TOOL_SEARCH: 'off' }).allowedTools()).not.toContain('ToolSearch');
  });

  it('hands the configured instructions to the runner', () => {
    const config = readEnv({ ...base, HUDDLE_AGENT_INSTRUCTIONS: 'Be brief.' });
    expect(runnerOptions(config, { env: {}, onError: () => undefined }).instructions).toBe('Be brief.');
  });
});

describe('wiring (IMM-2217)', () => {
  it('runs an unattended session unattended, and its Hello says so because the runner does', () => {
    const runner = runnerFor({ HUDDLE_UNATTENDED: '1', HUDDLE_ASK_PERMISSION: '1' });
    expect(runner.unattended()).toBe(true);
    expect(runner.holdsCalls()).toBe(false);
    expect(runner.allowedTools()).toEqual([]);
    expect(helloCapabilities(runner)).toEqual({
      allowedTools: [],
      permissionRequests: false,
      questionRequests: false,
      unattended: true,
      projectPermissionRules: false,
      liveMcpServers: false,
      liveSessionContext: true,
      sessionGoal: false,
      compactContext: false,
    });
  });

  it('runs an attended session attended, holding calls, and its Hello says so', () => {
    const runner = runnerFor({ HUDDLE_ASK_PERMISSION: '1' });
    expect(runner.unattended()).toBe(false);
    expect(runner.holdsCalls()).toBe(true);
    const caps = helloCapabilities(runner);
    expect(caps.unattended).toBe(false);
    expect(caps.permissionRequests).toBe(true);
    expect(caps.questionRequests).toBe(true);
    expect(caps.projectPermissionRules).toBe(true);
    expect(caps.compactContext).toBe(true);
    // No goal enforcer was handed to this runner, so it does not claim to enforce goals (IMM-3058).
    expect(caps.sessionGoal).toBe(false);
    expect(caps.allowedTools).toEqual(runner.allowedTools());
    expect(caps.allowedTools.length).toBeGreaterThan(0);
  });

  it('never advertises unattended for a runner that is not, whatever the env said', () => {
    for (const env of [{}, { HUDDLE_UNATTENDED: '1' }, { HUDDLE_ASK_PERMISSION: '1' }, { HUDDLE_UNATTENDED: 'true', HUDDLE_ASK_PERMISSION: '1' }]) {
      const runner = runnerFor(env);
      const caps = helloCapabilities(runner);
      expect(caps.unattended, JSON.stringify(env)).toBe(runner.unattended());
      expect(caps.permissionRequests, JSON.stringify(env)).toBe(runner.holdsCalls());
      expect(caps.projectPermissionRules, JSON.stringify(env)).toBe(runner.holdsCalls());
      expect(caps.allowedTools, JSON.stringify(env)).toEqual(runner.allowedTools());
    }
  });

  it('never holds calls unattended, even given askPermission as well', () => {
    const config = { ...readEnv(base), unattended: true, askPermission: true };
    const mapper = new Mapper({ model: 'test-model', provider: 'test-provider' });
    const runner = new Runner(mapper, runnerOptions(config, { env: {}, onError: () => undefined }), () => undefined);
    expect(runner.unattended()).toBe(true);
    expect(runner.holdsCalls()).toBe(false);
    expect(helloCapabilities(runner)).toMatchObject({ permissionRequests: false, questionRequests: false, unattended: true });
  });
});

describe('promptHandler (IMM-2219, IMM-2221, IMM-2220)', () => {
  it("gives the runner the prompt's output schema, temperature, fresh flag and attachments, by name", () => {
    const calls: unknown[][] = [];
    const onPrompt = promptHandler({ prompt: (...args: unknown[]) => void calls.push(args) } as Pick<Runner, 'prompt'>);
    const data = new Uint8Array([1, 2, 3]);
    onPrompt(
      create(PromptSchema, {
        promptId: 'p1',
        text: 'cold',
        outputSchema: { type: 'object' },
        temperature: 0,
        fresh: true,
        attachments: [create(PromptAttachmentSchema, { mediaType: 'application/zip', data, name: 'a.zip' })],
      }),
    );
    onPrompt(create(PromptSchema, { promptId: 'p2', text: 'default' }));
    expect(calls).toStrictEqual([
      [
        'p1',
        'cold',
        {
          outputSchema: { type: 'object' },
          temperature: 0,
          fresh: true,
          attachments: [{ mediaType: 'application/zip', data, name: 'a.zip', inline: false }],
        },
      ],
      ['p2', 'default', { outputSchema: undefined, temperature: undefined, fresh: false, attachments: [] }],
    ]);
  });

  // Every Prompt field but the id and the text must reach the runner under
  // its own name, so a field added to the proto and to the runner but not to
  // promptHandler fails here rather than being dropped silently.
  it('passes on every Prompt field', () => {
    const calls: unknown[][] = [];
    const onPrompt = promptHandler({ prompt: (...args: unknown[]) => void calls.push(args) } as Pick<Runner, 'prompt'>);
    onPrompt(create(PromptSchema, { promptId: 'p1', text: 't' }));
    const passed = Object.keys(calls[0][2] as object).sort();
    const fields = PromptSchema.fields.map((f) => f.localName).filter((n) => n !== 'promptId' && n !== 'text').sort();
    expect(fields).toContain('fresh');
    expect(passed).toStrictEqual(fields);
  });
});

describe('wiring (IMM-2655)', () => {
  it('the hub callback settles a call by its result, and nothing else fails it', async () => {
    let n = 0;
    const broker = new DispatchBroker(() => true, () => `r${++n}`);
    const h = dispatchHandlers(broker);
    const a = broker.dispatch({ prompt: 'a' }, 'ta');
    h.onDispatchResult(create(DispatchResultSchema, { requestId: 'r1', text: 'A' }));
    await expect(a).resolves.toMatchObject({ ok: true, text: 'A' });
    expect(Object.keys(h)).toEqual(['onDispatchResult', 'onAttached']);
  });

  it('hands the dispatch broker to the runner, and an unattended Hello advertises no dispatch tool', () => {
    const broker = new DispatchBroker(() => true);
    const config = readEnv({ ...base });
    expect(runnerOptions(config, { env: {}, onError: () => undefined, dispatch: broker }).dispatch).toBe(broker);
    const attended = new Runner(new Mapper({ model: 'm', provider: 'p' }), runnerOptions(config, { env: {}, onError: () => undefined, dispatch: broker }), () => undefined);
    expect(helloCapabilities(attended).allowedTools).toContain(DISPATCH_TOOL);
    const unattended = new Runner(
      new Mapper({ model: 'm', provider: 'p' }),
      runnerOptions(readEnv({ ...base, HUDDLE_UNATTENDED: '1' }), { env: {}, onError: () => undefined, dispatch: broker }),
      () => undefined,
    );
    expect(helloCapabilities(unattended).allowedTools).not.toContain(DISPATCH_TOOL);
  });
});

describe('wiring (IMM-2879)', () => {
  const plugin = () => '/config/huddle-skills';

  it('hands the skills plugin to an attended runner, and never to an unattended one', () => {
    const attended = runnerOptions(readEnv(base), { env: {}, onError: () => undefined, skillsPlugin: plugin });
    expect(attended.skillsPlugin?.()).toBe('/config/huddle-skills');
    const unattended = runnerOptions(readEnv({ ...base, HUDDLE_UNATTENDED: '1' }), { env: {}, onError: () => undefined, skillsPlugin: plugin });
    expect(unattended.skillsPlugin).toBeUndefined();
    const coder = runnerOptions(readEnv({ ...base, HUDDLE_PROFILE: 'coder' }), { env: {}, onError: () => undefined, skillsPlugin: plugin });
    expect(coder.skillsPlugin).toBeUndefined();
  });

  it('the hub callback settles a fetch by its answer', async () => {
    const sent: string[] = [];
    const broker = new SkillBroker((r) => (sent.push(r.requestId), true), 1000);
    const p = broker.fetch('aaaaaaaa-aaaa-4aaa-8aaa-000000000001');
    skillHandlers(broker).onSkillBundle(create(SkillBundleSchema, { requestId: sent[0], skillId: 'aaaaaaaa-aaaa-4aaa-8aaa-000000000001' }));
    await expect(p).resolves.toMatchObject({ skillId: 'aaaaaaaa-aaaa-4aaa-8aaa-000000000001' });
  });
});
