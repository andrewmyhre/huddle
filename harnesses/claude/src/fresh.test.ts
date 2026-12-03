// Fresh turns (IMM-2221): a prompt marked fresh runs in an SDK query of its
// own, under a new session id that is neither resumed nor saved, so its turn
// sees none of the session's earlier turns, while the harness process (the
// Runner) stays up. The next prompt that is not fresh resumes the session's
// own conversation.
//
// The fake here models the one thing that matters for the claim: an SDK
// session's history. Each query loads the transcript of the session it
// resumes (none for a new session), appends every prompt it takes in, and
// saves the result under its session id unless persistSession is false, as
// the CLI does with ~/.claude/projects. Its "model" answers "what word?"
// from that history only, so a turn can name the word only if its query was
// given the turn that said it.

import { describe, expect, it, vi } from 'vitest';
import type { SDKMessage, SDKUserMessage } from '@anthropic-ai/claude-agent-sdk';
import { toJson } from '@bufbuild/protobuf';
import { ValueSchema } from '@bufbuild/protobuf/wkt';
import type { AgentEvent, Message, StateChanged, TurnCompleted, TurnStarted } from './gen/huddle/harness/v1/harness_pb.js';
import { Mapper } from './mapper.js';
import { FakeCli } from './cliStamp.js';
import {
  DISABLE_AUTO_MEMORY_ENV,
  EXTRA_BODY_ENV,
  FRESH_QUERY_FAILED_REASON,
  FRESH_WAIT_REASON,
  FRESH_WAITING_REASON,
  RETURN_WAIT_REASON,
  RETURN_WAITING_REASON,
  COMPACT_FRESH_REASON,
  Runner,
  type QueryFn,
  type QueryHandle,
  type RunnerOptions,
} from './runner.js';

const SESSION = '11111111-2222-3333-4444-555555555555';
const SCHEMA = { type: 'object', properties: { word: { type: 'string' } }, required: ['word'], additionalProperties: false };
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

type Options = Parameters<QueryFn>[0]['options'];

/** What the fake model says to text, given the history its query holds (text included). */
function answer(history: string[], text: string): string {
  if (!/what word/i.test(text)) return 'ok';
  for (const h of history) {
    const m = /remember the word (\w+)/i.exec(h);
    if (m) return m[1]!;
  }
  return 'I do not know which word';
}

interface FakeQuery {
  options: Options;
  /** The session id this query runs: the one it resumed, or the one it was started under. */
  session: string;
  /** The history this query started with, loaded from the store. */
  loaded: string[];
  /** The prompts it took in. */
  prompts: string[];
  closed(): boolean;
  /** Answer the oldest prompt taken in and not answered yet. */
  respond(): void;
  /** End the query's stream with err, as a CLI that dies does. */
  fail(err: unknown): void;
  /** Deliver one frame as it is. */
  raw(frame: Record<string, unknown>): void;
}

/**
 * A queryFn whose queries keep transcripts in store, by session id. With
 * auto, each query answers a prompt as soon as it takes it in; without it,
 * the test calls respond().
 */
function fakeSdk(opts: { auto?: boolean } = {}) {
  const auto = opts.auto ?? true;
  const store = new Map<string, string[]>();
  const queries: FakeQuery[] = [];
  const contextReads: string[] = [];
  const queryFn: QueryFn = ({ prompt, options }) => {
    const session = options.resume ?? options.sessionId ?? `sdk-${queries.length}`;
    const loaded = options.resume ? [...(store.get(options.resume) ?? [])] : [];
    const history = [...loaded];
    const prompts: string[] = [];
    const unanswered: string[] = [];
    const cli = new FakeCli();
    const queue: Array<{ value?: SDKMessage; err?: unknown }> = [];
    const waiters: Array<{ resolve: (r: IteratorResult<SDKMessage>) => void; reject: (e: unknown) => void }> = [];
    let isClosed = false;
    const deliver = (item: { value?: SDKMessage; err?: unknown }): void => {
      const w = waiters.shift();
      if (!w) {
        queue.push(item);
        return;
      }
      if (item.err !== undefined) w.reject(item.err);
      else w.resolve({ value: item.value!, done: false });
    };
    const emit = (raw: Record<string, unknown>): void => {
      for (const f of cli.frames(raw)) deliver({ value: f as unknown as SDKMessage });
    };
    const respond = (): void => {
      const t = unanswered.shift();
      if (t === undefined) throw new Error('fake: nothing to answer');
      const reply = answer(history, t);
      setImmediate(() => {
        emit({ type: 'system', subtype: 'init', session_id: session, cwd: '/work' });
        emit({ type: 'assistant', parent_tool_use_id: null, session_id: session, message: { content: [{ type: 'text', text: reply }] } });
        const structured = options.outputFormat ? { structured_output: { word: reply } } : {};
        emit({ type: 'result', subtype: 'success', is_error: false, result: reply, session_id: session, ...structured });
        deliver({ value: { type: 'system', subtype: 'session_state_changed', state: 'idle', session_id: session } as unknown as SDKMessage });
      });
    };
    void (async () => {
      for await (const m of prompt as AsyncIterable<SDKUserMessage>) {
        const t = String(m.message.content);
        prompts.push(t);
        history.push(t);
        if (options.persistSession !== false) store.set(session, [...history]);
        cli.send(m.uuid);
        unanswered.push(t);
        if (auto) respond();
      }
    })();
    const handle: QueryHandle = {
      interrupt: vi.fn(async () => undefined),
      // IMM-2455: which session's fill was read.
      getContextUsage: vi.fn(async () => {
        contextReads.push(session);
        return { totalTokens: 1, rawMaxTokens: 10 };
      }),
      close: vi.fn(() => {
        isClosed = true;
        for (const w of waiters.splice(0)) w.resolve({ value: undefined, done: true });
      }),
      [Symbol.asyncIterator]() {
        return {
          next(): Promise<IteratorResult<SDKMessage>> {
            const item = queue.shift();
            if (item?.err !== undefined) return Promise.reject(item.err);
            if (item) return Promise.resolve({ value: item.value!, done: false });
            if (isClosed) return Promise.resolve({ value: undefined, done: true });
            return new Promise((resolve, reject) => waiters.push({ resolve, reject }));
          },
        };
      },
    };
    queries.push({
      options,
      session,
      loaded,
      prompts,
      closed: () => isClosed,
      respond,
      fail: (err) => setImmediate(() => deliver({ err })),
      raw: (frame) => setImmediate(() => deliver({ value: frame as unknown as SDKMessage })),
    });
    return handle;
  };
  return { store, queries, queryFn, contextReads };
}

const flush = async (): Promise<void> => {
  for (let i = 0; i < 8; i++) await new Promise((resolve) => setImmediate(resolve));
};

function makeRunner(opts: Partial<RunnerOptions> = {}, sdk = fakeSdk()) {
  const events: AgentEvent[] = [];
  const mapper = new Mapper({ model: 'm', provider: 'p', now: () => new Date(1_700_000_000_000) });
  // The real lookup reads the store, as getSessionMessages reads the disk.
  const lookupTranscript = vi.fn(async (id: string) => sdk.store.get(id) ?? []);
  const onError = vi.fn();
  const runner = new Runner(
    mapper,
    { cwd: '/work', session: { id: SESSION, resume: false }, lookupTranscript, onError, ...opts },
    (ev) => events.push(ev),
    sdk.queryFn,
  );
  let ended = false;
  const done = runner.start().then(() => {
    ended = true;
  });
  return { runner, events, sdk, lookupTranscript, onError, done, ended: () => ended };
}

function completions(events: AgentEvent[]): TurnCompleted[] {
  return events.flatMap((e) => (e.kind.case === 'turnCompleted' ? [e.kind.value as TurnCompleted] : []));
}

/** The text main said in prompt promptId's turn. */
function replyTo(events: AgentEvent[], promptId: string): string {
  let inTurn = false;
  const out: string[] = [];
  for (const e of events) {
    if (e.kind.case === 'turnStarted') inTurn = (e.kind.value as TurnStarted).promptId === promptId;
    if (e.kind.case === 'turnCompleted') inTurn = false;
    if (inTurn && e.kind.case === 'message' && e.agentId === 'main') out.push((e.kind.value as Message).text);
  }
  return out.join('');
}

/**
 * Asserts that a fresh query's options carry no way back into any earlier
 * conversation: none of the SDK's session-continuing options (resume,
 * continue, forkSession, resumeSessionAt), a new session id, nothing saved,
 * and auto-memory off in both places the CLI reads it.
 */
function expectFreshOptions(options: Record<string, unknown>): void {
  for (const key of ['resume', 'continue', 'forkSession', 'resumeSessionAt']) {
    expect(options[key], key).toBeUndefined();
  }
  expect(options.sessionId).toMatch(UUID);
  expect(options.sessionId).not.toBe(SESSION);
  expect(options.persistSession).toBe(false);
  expect(options.settings).toEqual({ autoMemoryEnabled: false });
  expect((options.env as Record<string, string>)[DISABLE_AUTO_MEMORY_ENV]).toBe('1');
}

describe('fresh turns (IMM-2221)', () => {
  it('reads no fill of a fresh query and refuses to compact it (IMM-2455)', async () => {
    const { runner, events, sdk } = makeRunner();
    runner.prompt('p1', 'remember the word kumquat');
    await flush();
    expect(sdk.contextReads).toEqual([SESSION]);
    runner.prompt('p2', 'what word?', { fresh: true });
    // The fresh prompt waits for its query: refused while it does.
    runner.compactContext('c0');
    expect(events.filter((e) => e.kind.case === 'compaction').at(-1)?.kind.value).toMatchObject({ requestId: 'c0', error: expect.stringMatching(/./) });
    expect(sdk.queries).toHaveLength(1);
    await flush();
    expect(replyTo(events, 'p2')).toBe('I do not know which word');
    expect(sdk.contextReads).toEqual([SESSION]);
    runner.compactContext('c1');
    const last = events.filter((e) => e.kind.case === 'compaction').at(-1);
    expect(last?.kind.value).toMatchObject({ requestId: 'c1', error: COMPACT_FRESH_REASON });
    await runner.stop();
  });

  it('runs a fresh turn 2 with none of turn 1, in a new unsaved session, without restarting the harness', async () => {
    const { runner, events, sdk, lookupTranscript, ended } = makeRunner();
    runner.prompt('p1', 'remember the word kumquat');
    await flush();
    expect(replyTo(events, 'p1')).toBe('ok');

    runner.prompt('p2', 'what word?', { fresh: true });
    await flush();
    expect(replyTo(events, 'p2')).toBe('I do not know which word');

    // The second query got no history: a new session id, no resume of the first.
    expect(sdk.queries).toHaveLength(2);
    const [first, fresh] = sdk.queries;
    expect(first!.session).toBe(SESSION);
    expect(first!.closed()).toBe(true);
    expectFreshOptions(fresh!.options as Record<string, unknown>);
    expect(fresh!.loaded).toEqual([]);
    expect(fresh!.prompts).toEqual(['what word?']);
    // A fresh query needs no transcript: nothing was looked up for it.
    expect(lookupTranscript).not.toHaveBeenCalled();
    // Nothing of the fresh turn was saved, and the session's own transcript is untouched.
    expect([...sdk.store.keys()]).toEqual([SESSION]);
    expect(sdk.store.get(SESSION)).toEqual(['remember the word kumquat']);

    // No harness restart: the same runner, its session never ended.
    expect(ended()).toBe(false);
    expect(completions(events).map((c) => [c.promptId, c.success])).toEqual([
      ['p1', true],
      ['p2', true],
    ]);
    await runner.stop();
  });

  it('runs a fresh turn at its temperature, and the way back at the provider default', async () => {
    const { runner, events, sdk } = makeRunner();
    runner.prompt('p1', 'remember the word kumquat');
    await flush();
    runner.prompt('p2', 'what word?', { fresh: true, temperature: 0.2 });
    await flush();
    expect(replyTo(events, 'p2')).toBe('I do not know which word');
    const fresh = sdk.queries[1]!;
    expectFreshOptions(fresh.options as Record<string, unknown>);
    expect(fresh.options.env?.[EXTRA_BODY_ENV]).toBe('{"temperature":0.2}');
    runner.prompt('p3', 'what word?');
    await flush();
    expect(replyTo(events, 'p3')).toBe('kumquat');
    expect(sdk.queries).toHaveLength(3);
    expect(sdk.queries[2]!.options.env?.[EXTRA_BODY_ENV]).toBeUndefined();
    await runner.stop();
  });

  it('never runs a fresh prompt in a fresh query of another temperature', async () => {
    const { runner, events, sdk } = makeRunner();
    runner.prompt('p1', 'one', { fresh: true, temperature: 0.2 });
    await flush();
    runner.prompt('p2', 'two', { fresh: true, temperature: 0.9 });
    await flush();
    expect(sdk.queries.slice(1).map((q) => q.options.env?.[EXTRA_BODY_ENV])).toEqual(['{"temperature":0.2}', '{"temperature":0.9}']);
    expect(completions(events).map((c) => c.promptId)).toEqual(['p1', 'p2']);
    await runner.stop();
  });

  it('still answers a non-fresh turn 2 from turn 1, in the same query', async () => {
    const { runner, events, sdk, ended } = makeRunner();
    runner.prompt('p1', 'remember the word kumquat');
    await flush();
    runner.prompt('p2', 'what word?');
    await flush();
    expect(replyTo(events, 'p2')).toBe('kumquat');
    expect(sdk.queries).toHaveLength(1);
    expect(sdk.queries[0]!.prompts).toEqual(['remember the word kumquat', 'what word?']);
    expect(ended()).toBe(false);
    await runner.stop();
  });

  it('goes back to the session conversation after a fresh turn: the next turn is resumed from before it', async () => {
    const { runner, events, sdk, lookupTranscript, ended } = makeRunner();
    runner.prompt('p1', 'remember the word kumquat');
    await flush();
    runner.prompt('p2', 'remember the word durian', { fresh: true });
    await flush();
    runner.prompt('p3', 'what word?');
    await flush();
    // The fresh turn's word never reached the session's conversation.
    expect(replyTo(events, 'p3')).toBe('kumquat');
    expect(sdk.queries).toHaveLength(3);
    const back = sdk.queries[2]!;
    expect(back.options.resume).toBe(SESSION);
    expect(back.options.sessionId).toBeUndefined();
    expect(back.options.persistSession).toBeUndefined();
    // Auto-memory is left as it was for the session's own conversation.
    expect(back.options.settings).toBeUndefined();
    expect(back.options.env?.[DISABLE_AUTO_MEMORY_ENV]).toBeUndefined();
    expect(back.loaded).toEqual(['remember the word kumquat']);
    expect(lookupTranscript).toHaveBeenCalledTimes(1);
    expect(lookupTranscript).toHaveBeenCalledWith(SESSION, { dir: '/work' });
    expect(ended()).toBe(false);
    await runner.stop();
  });

  it('gives every fresh turn a new session of its own, and keeps prompts in order', async () => {
    const { runner, events, sdk } = makeRunner();
    runner.prompt('p1', 'remember the word kumquat', { fresh: true });
    runner.prompt('p2', 'what word?', { fresh: true });
    runner.prompt('p3', 'what word?');
    await flush();
    expect(completions(events).map((c) => c.promptId)).toEqual(['p1', 'p2', 'p3']);
    // Fresh p2 does not see fresh p1, and p3 sees neither.
    expect(replyTo(events, 'p2')).toBe('I do not know which word');
    expect(replyTo(events, 'p3')).toBe('I do not know which word');
    // The first query, never sent anything, then one query per fresh prompt, then the session's again.
    expect(sdk.queries).toHaveLength(4);
    const ids = sdk.queries.slice(1, 3).map((q) => q.options.sessionId);
    expect(new Set([...ids, SESSION]).size).toBe(3);
    expect(sdk.queries[1]!.prompts).toEqual(['remember the word kumquat']);
    expect(sdk.queries[2]!.prompts).toEqual(['what word?']);
    // The session had no transcript yet, so its query starts under its id, still not resumed.
    expect(sdk.queries[3]!.options.sessionId).toBe(SESSION);
    expect(sdk.queries[3]!.options.resume).toBeUndefined();
    await runner.stop();
  });

  it('never folds a fresh prompt into a running turn: it waits for the turn to end', async () => {
    const sdk = fakeSdk({ auto: false });
    const { runner, events } = makeRunner({}, sdk);
    runner.prompt('p1', 'remember the word kumquat');
    await flush();
    runner.prompt('p2', 'what word?', { fresh: true });
    await flush();
    // p1's turn is still open: p2 went nowhere.
    expect(sdk.queries).toHaveLength(1);
    expect(sdk.queries[0]!.prompts).toEqual(['remember the word kumquat']);
    sdk.queries[0]!.respond();
    await flush();
    expect(sdk.queries).toHaveLength(2);
    expect(sdk.queries[1]!.prompts).toEqual(['what word?']);
    sdk.queries[1]!.respond();
    await flush();
    expect(replyTo(events, 'p2')).toBe('I do not know which word');
    await runner.stop();
  });

  it('never folds a prompt that is not fresh into a fresh turn', async () => {
    const sdk = fakeSdk({ auto: false });
    const { runner, events } = makeRunner({}, sdk);
    runner.prompt('p1', 'remember the word kumquat');
    await flush();
    sdk.queries[0]!.respond();
    await flush();
    runner.prompt('p2', 'remember the word durian', { fresh: true });
    await flush();
    runner.prompt('p3', 'what word?');
    await flush();
    expect(sdk.queries).toHaveLength(2);
    expect(sdk.queries[1]!.prompts).toEqual(['remember the word durian']);
    sdk.queries[1]!.respond();
    await flush();
    expect(sdk.queries).toHaveLength(3);
    expect(sdk.queries[2]!.prompts).toEqual(['what word?']);
    sdk.queries[2]!.respond();
    await flush();
    expect(replyTo(events, 'p3')).toBe('kumquat');
    await runner.stop();
  });

  it('runs a fresh structured turn in a fresh query with the output format', async () => {
    const { runner, events, sdk } = makeRunner();
    runner.prompt('p1', 'remember the word kumquat');
    await flush();
    runner.prompt('p2', 'what word?', { outputSchema: SCHEMA, fresh: true });
    await flush();
    const q = sdk.queries[1]!;
    expect(q.options.outputFormat).toEqual({ type: 'json_schema', schema: SCHEMA });
    expect(q.options.resume).toBeUndefined();
    expect(q.options.sessionId).toMatch(UUID);
    expect(q.options.persistSession).toBe(false);
    const done = completions(events).find((c) => c.promptId === 'p2')!;
    expect(done.success).toBe(true);
    expect(toJson(ValueSchema, done.structuredOutput!)).toEqual({ word: 'I do not know which word' });
    // A structured prompt that is not fresh after it still gets the history.
    runner.prompt('p3', 'what word?', { outputSchema: SCHEMA });
    await flush();
    expect(sdk.queries[2]!.options.resume).toBe(SESSION);
    expect(toJson(ValueSchema, completions(events).find((c) => c.promptId === 'p3')!.structuredOutput!)).toEqual({ word: 'kumquat' });
    await runner.stop();
  });

  it('runs a fresh turn of an unattended session unattended too', async () => {
    const { runner, events, sdk } = makeRunner({ unattended: true });
    runner.prompt('p1', 'remember the word kumquat');
    await flush();
    runner.prompt('p2', 'what word?', { fresh: true });
    await flush();
    const q = sdk.queries[1]!;
    expect(q.options.persistSession).toBe(false);
    expect(q.options.tools).toEqual([]);
    expect(q.options.permissionMode).toBe('dontAsk');
    expect(q.options.verbatimPrompts).toBe(true);
    expect(replyTo(events, 'p2')).toBe('I do not know which word');
    await runner.stop();
  });

  it('remembers the session id the SDK picked, when Huddle named none, to go back to after a fresh turn', async () => {
    const { runner, events, sdk } = makeRunner({ session: undefined });
    runner.prompt('p1', 'remember the word kumquat');
    await flush();
    expect(sdk.queries[0]!.session).toBe('sdk-0');
    runner.prompt('p2', 'what word?', { fresh: true });
    await flush();
    // The fresh query's frames named its own id; the way back must not take it.
    runner.prompt('p3', 'what word?');
    await flush();
    expect(sdk.queries[2]!.options.resume).toBe('sdk-0');
    expect(replyTo(events, 'p3')).toBe('kumquat');
    await runner.stop();
  });

  it('lets the SDK pick the session id when the first turn was fresh and Huddle named none', async () => {
    const { runner, sdk } = makeRunner({ session: undefined });
    runner.prompt('p1', 'remember the word kumquat', { fresh: true });
    await flush();
    runner.prompt('p2', 'what word?');
    await flush();
    // The fresh query's id is not the session's: nothing to resume, nothing to start under.
    expect(sdk.queries).toHaveLength(3);
    expect(sdk.queries[2]!.options.resume).toBeUndefined();
    expect(sdk.queries[2]!.options.sessionId).toBeUndefined();
    await runner.stop();
  });

  it('starts the next fresh prompt in a fresh query after a fresh query ends on its own', async () => {
    const sdk = fakeSdk({ auto: false });
    const { runner, events } = makeRunner({}, sdk);
    runner.prompt('p1', 'remember the word kumquat', { fresh: true });
    runner.prompt('p2', 'what word?', { fresh: true });
    await flush();
    sdk.queries[1]!.fail(new Error('boom'));
    await flush();
    // Straight to the next fresh query: no detour through the session's own.
    expect(sdk.queries).toHaveLength(3);
    expect(sdk.queries[2]!.options.persistSession).toBe(false);
    expect(sdk.queries[2]!.prompts).toEqual(['what word?']);
    sdk.queries[2]!.respond();
    await flush();
    expect(completions(events).map((c) => [c.promptId, c.success])).toEqual([
      ['p1', false],
      ['p2', true],
    ]);
    await runner.stop();
  });

  it('does not count a fresh turn as the session having a transcript when the lookup fails', async () => {
    const sdk = fakeSdk();
    const { runner, events, lookupTranscript, onError } = makeRunner({}, sdk);
    // The session has run nothing of its own; a fresh turn writes no transcript of it.
    runner.prompt('p1', 'remember the word kumquat', { fresh: true });
    await flush();
    lookupTranscript.mockRejectedValueOnce(new Error('disk gone'));
    runner.prompt('p2', 'what word?');
    await flush();
    expect(lookupTranscript).toHaveBeenCalledTimes(1);
    expect(onError).toHaveBeenCalledTimes(1);
    // Resuming a session with no transcript would fail; it is started under its id instead.
    expect(sdk.queries[2]!.options.resume).toBeUndefined();
    expect(sdk.queries[2]!.options.sessionId).toBe(SESSION);
    expect(replyTo(events, 'p2')).toBe('I do not know which word');
    await runner.stop();
  });

  it('fails only the fresh turn when its query ends on its own, and the session goes on', async () => {
    const sdk = fakeSdk({ auto: false });
    const { runner, events, ended } = makeRunner({}, sdk);
    runner.prompt('p1', 'remember the word kumquat');
    await flush();
    sdk.queries[0]!.respond();
    await flush();
    runner.prompt('p2', 'what word?', { fresh: true });
    await flush();
    sdk.queries[1]!.fail(new Error('boom'));
    await flush();
    const failed = completions(events).find((c) => c.promptId === 'p2')!;
    expect(failed.success).toBe(false);
    expect(failed.error).toContain(FRESH_QUERY_FAILED_REASON);
    expect(failed.error).toContain('boom');
    expect(ended()).toBe(false);
    runner.prompt('p3', 'what word?');
    await flush();
    expect(sdk.queries).toHaveLength(3);
    sdk.queries[2]!.respond();
    await flush();
    expect(replyTo(events, 'p3')).toBe('kumquat');
    await runner.stop();
  });

  it('names a fresh turn in its wait and its failure when the query stays busy', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      const sdk = fakeSdk({ auto: false });
      // A resumed first query is busy (settling) until it says idle or SETTLE_MS passes.
      const { runner, events } = makeRunner({ session: { id: SESSION, resume: true }, swapWaitMs: 1000 }, sdk);
      runner.prompt('p1', 'what word?', { fresh: true });
      await flush();
      const waiting = events.flatMap((e) => (e.kind.case === 'stateChanged' ? [(e.kind.value as StateChanged).reason] : []));
      expect(waiting.some((r) => r.startsWith(FRESH_WAITING_REASON))).toBe(true);
      vi.advanceTimersByTime(1000);
      await flush();
      const failed = completions(events).find((c) => c.promptId === 'p1')!;
      expect(failed.error.startsWith(FRESH_WAIT_REASON)).toBe(true);
      expect(sdk.queries).toHaveLength(1);
      await runner.stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it('names the way back in its wait and its failure when a fresh turn leaves work running', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      const sdk = fakeSdk({ auto: false });
      const { runner, events } = makeRunner({ swapWaitMs: 1000 }, sdk);
      runner.prompt('p1', 'remember the word kumquat', { fresh: true });
      await flush();
      sdk.queries[1]!.respond();
      await flush();
      // The fresh query reports a background task still running after its turn.
      sdk.queries[1]!.raw({ type: 'system', subtype: 'background_tasks_changed', tasks: [{ task_id: 'bg0', task_type: 'local_bash', description: 'd' }] });
      await flush();
      runner.prompt('p2', 'what word?');
      await flush();
      const reasons = events.flatMap((e) => (e.kind.case === 'stateChanged' ? [(e.kind.value as StateChanged).reason] : []));
      expect(reasons.some((r) => r.startsWith(RETURN_WAITING_REASON))).toBe(true);
      vi.advanceTimersByTime(1000);
      await flush();
      expect(completions(events).find((c) => c.promptId === 'p2')!.error.startsWith(RETURN_WAIT_REASON)).toBe(true);
      await runner.stop();
    } finally {
      vi.useRealTimers();
    }
  });
});
