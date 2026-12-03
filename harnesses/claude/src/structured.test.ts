// Structured output (IMM-2192): a prompt with an output schema runs in a
// query started with Options.outputFormat, resumed from the same session, and
// its TurnCompleted carries the SDK's structured_output.

import { describe, expect, it, vi } from 'vitest';
import type { SDKMessage, SDKUserMessage } from '@anthropic-ai/claude-agent-sdk';
import { toJson } from '@bufbuild/protobuf';
import { ValueSchema } from '@bufbuild/protobuf/wkt';
import {
  AgentState,
  BackgroundTaskKind,
  TurnFailure,
  type AgentEvent,
  type AgentFinished,
  type BackgroundTasksChanged,
  PermissionOutcome,
  type PermissionRequested,
  type PermissionResolved,
  type StateChanged,
  type ToolFinished,
  type TurnCompleted,
} from './gen/huddle/harness/v1/harness_pb.js';
import { DispatchBroker } from './dispatch.js';
import { Mapper, NO_STRUCTURED_OUTPUT_REASON, STRUCTURED_RETRIES_REASON } from './mapper.js';
import { countedTurnIds, FakeCli } from './cliStamp.js';
import { PATTERN_MISMATCH_REASON } from './patterns.js';
import {
  canonicalJson,
  DENY_REASON,
  EXTRA_BODY_ENV,
  extraBodyWithTemperature,
  ROOT_NOT_OBJECT_REASON,
  Runner,
  schemaProblem,
  STRUCTURED_OUTPUT_TOOL,
  STRUCTURED_QUERY_FAILED_REASON,
  SUBAGENT_QUERY_ENDED_REASON,
  SUBAGENT_STRUCTURED_REASON,
  SWAP_WAIT_REASON,
  SWAP_WAITING_REASON,
  SETTLE_MS,
  UNATTENDED_DENY_REASON,
  SUBAGENT_SESSION_STOPPED_REASON,
  describeTasks,
  type QueryFn,
  type QueryHandle,
  type RunnerOptions,
} from './runner.js';

const SCHEMA = { type: 'object', properties: { answer: { type: 'string' } }, required: ['answer'], additionalProperties: false };
const SESSION = '11111111-2222-3333-4444-555555555555';

type Options = Parameters<QueryFn>[0]['options'];
type HookCallback = (input: unknown, toolUseId: unknown, extra: unknown) => Promise<unknown>;

/** One fake SDK query: the test feeds its messages, or fails its stream. */
interface FakeQuery {
  options: Options;
  prompts: string[];
  handle: QueryHandle;
  feed(m: Record<string, unknown>): void;
  fail(err: unknown): void;
  /** Make close() fail the stream with err, as the SDK does after an error result. */
  failOnClose(err: unknown): void;
  closed(): boolean;
  hook(name: string): HookCallback;
}

/** A queryFn that makes a new FakeQuery on every call, as each query() is a new SDK process. */
function fakeQueries() {
  const queries: FakeQuery[] = [];
  const queryFn: QueryFn = ({ prompt, options }) => {
    const queue: Array<{ value?: SDKMessage; err?: unknown }> = [];
    const waiters: Array<{ resolve: (r: IteratorResult<SDKMessage>) => void; reject: (e: unknown) => void }> = [];
    let isClosed = false;
    let closeError: unknown;
    const prompts: string[] = [];
    // Each query is its own CLI process, so each has its own queue and
    // stamps on its own, from the uuid each pushed message carries
    // (FakeCli, IMM-2196).
    const cli = new FakeCli();
    void (async () => {
      for await (const m of prompt as AsyncIterable<SDKUserMessage>) {
        prompts.push(String(m.message.content));
        cli.send(m.uuid);
      }
    })();
    const deliver = (item: { value?: SDKMessage; err?: unknown }): void => {
      const w = waiters.shift();
      if (!w) {
        queue.push(item);
        return;
      }
      if (item.err !== undefined) w.reject(item.err);
      else w.resolve({ value: item.value!, done: false });
    };
    const handle: QueryHandle = {
      interrupt: vi.fn(async () => undefined),
      close: vi.fn(() => {
        isClosed = true;
        for (const w of waiters.splice(0)) {
          if (closeError !== undefined) w.reject(closeError);
          else w.resolve({ value: undefined, done: true });
        }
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
    // The CLI's level signals, as measured on 0.3.322 against a fake API:
    // after a turn's result it goes 'idle' unless a background SUB-AGENT is
    // live (its background-agent loop keeps it 'running' until the
    // notification turn for the last one is over). A background shell or
    // monitor task does not hold it: the CLI reports 'idle' while one runs,
    // and when it ends the set shrinks at once while 'running' comes only
    // when the notification turn starts. Tests feed that turn themselves.
    let liveAgents = 0;
    // Fed frames are delivered on the next macrotask, after the fake has read
    // any prompt pushed before them, as the CLI would have.
    const inbox: Array<{ raw?: Record<string, unknown>; err?: unknown }> = [];
    const later = (item: { raw?: Record<string, unknown>; err?: unknown }): void => {
      inbox.push(item);
      if (inbox.length > 1) return;
      setImmediate(() => {
        for (const it of inbox.splice(0)) {
          if (it.raw) for (const f of cli.frames(it.raw)) feedNow(f);
          else deliver({ err: it.err });
        }
      });
    };
    const feed = (raw: Record<string, unknown>): void => later({ raw });
    const feedNow = (m: Record<string, unknown>): void => {
      if (m.type === 'system' && m.subtype === 'background_tasks_changed') {
        liveAgents = (m.tasks as Array<{ task_type: string }>).filter((t) => t.task_type === 'local_agent').length;
      }
      deliver({ value: m as SDKMessage });
      if (m.type === 'result' && liveAgents === 0) deliver({ value: idleState() as unknown as SDKMessage });
    };
    const fq: FakeQuery = {
      options,
      prompts,
      handle,
      feed,
      fail: (err) => later({ err }),
      failOnClose: (err) => {
        closeError = err;
      },
      closed: () => isClosed,
      hook: (name) => {
        const hooks = options.hooks as Record<string, Array<{ hooks: HookCallback[] }>>;
        return hooks[name]![0]!.hooks[0]!;
      },
    };
    queries.push(fq);
    return handle;
  };
  return { queries, queryFn };
}

const flush = async (): Promise<void> => {
  for (let i = 0; i < 5; i++) await new Promise((resolve) => setImmediate(resolve));
};

function makeRunner(opts: Partial<RunnerOptions> = {}, transcript: unknown[] = [{}]) {
  const events: AgentEvent[] = [];
  const mapper = new Mapper({ model: 'm', provider: 'p', now: () => new Date(1_700_000_000_000), newTurnId: countedTurnIds() });
  const fake = fakeQueries();
  const lookupTranscript = vi.fn(async () => transcript);
  const onError = vi.fn();
  const runner = new Runner(
    mapper,
    // A fresh first query: a resumed one starts settling (see its own tests).
    { cwd: '/work', session: { id: SESSION, resume: false }, lookupTranscript, onError, ...opts },
    (ev) => events.push(ev),
    fake.queryFn,
  );
  return { runner, events, fake, lookupTranscript, onError };
}

const init = () => ({ type: 'system', subtype: 'init', session_id: SESSION });
const idleState = () => ({ type: 'system', subtype: 'session_state_changed', state: 'idle', session_id: SESSION });
const bgTasks = (...types: string[]) => ({ type: 'system', subtype: 'background_tasks_changed', tasks: types.map((t, i) => ({ task_id: `bg${i}`, task_type: t, description: 'd' })) });
const text = (t: string) => ({ type: 'assistant', parent_tool_use_id: null, message: { content: [{ type: 'text', text: t }] } });
const ok = (extra: Record<string, unknown> = {}) => ({ type: 'result', subtype: 'success', is_error: false, result: 'ok', ...extra });

function completions(events: AgentEvent[]): TurnCompleted[] {
  return events.flatMap((e) => (e.kind.case === 'turnCompleted' ? [e.kind.value as TurnCompleted] : []));
}

describe('schemaProblem and canonicalJson', () => {
  it('accepts a root that declares type "object"', () => {
    expect(schemaProblem({ type: 'object' })).toBeUndefined();
    expect(schemaProblem({ type: 'object', properties: {} })).toBeUndefined();
  });

  it('refuses any other root, as the CLI lint does', () => {
    expect(schemaProblem({ type: 'string' })).toBe(ROOT_NOT_OBJECT_REASON);
    expect(schemaProblem({ type: ['array', 'null'] })).toBe(ROOT_NOT_OBJECT_REASON);
    expect(schemaProblem({ type: ['object', 'null'] })).toBe(ROOT_NOT_OBJECT_REASON);
    expect(schemaProblem({ type: ['object'] })).toBe(ROOT_NOT_OBJECT_REASON);
    expect(schemaProblem({ properties: {} })).toBe(ROOT_NOT_OBJECT_REASON);
  });

  it('gives equal schemas the same key whatever their key order', () => {
    expect(canonicalJson({ b: 1, a: [{ d: 2, c: null }] })).toBe(canonicalJson({ a: [{ c: null, d: 2 }], b: 1 }));
    expect(canonicalJson({ a: 1 })).not.toBe(canonicalJson({ a: 2 }));
  });
});

describe('structured turns', () => {
  it('runs an unstructured prompt in the first query, as before', async () => {
    const { runner, events, fake } = makeRunner({ session: { id: SESSION, resume: true } });
    void runner.start();
    runner.prompt('p1', 'hello');
    await flush();
    expect(fake.queries).toHaveLength(1);
    expect(fake.queries[0]!.options.outputFormat).toBeUndefined();
    expect(fake.queries[0]!.options.resume).toBe(SESSION);
    expect(fake.queries[0]!.prompts).toEqual(['hello']);
    fake.queries[0]!.feed(init());
    fake.queries[0]!.feed(text('hi'));
    fake.queries[0]!.feed(ok({ structured_output: { stray: true } }));
    await flush();
    const [done] = completions(events);
    expect(done!.promptId).toBe('p1');
    expect(done!.success).toBe(true);
    // An unstructured turn never carries a value, even when the SDK sends one.
    expect(done!.structuredOutput).toBeUndefined();
    expect(done!.failure).toBe(TurnFailure.UNSPECIFIED);
    await runner.stop();
  });

  it('runs a structured prompt in a query resumed with the output format and reports the value', async () => {
    const { runner, events, fake, lookupTranscript } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'give me json', { outputSchema: SCHEMA });
    await flush();
    expect(fake.queries).toHaveLength(2);
    expect(fake.queries[0]!.closed()).toBe(true);
    const q = fake.queries[1]!;
    expect(q.options.outputFormat).toEqual({ type: 'json_schema', schema: SCHEMA });
    expect(q.options.resume).toBe(SESSION);
    expect(q.options.sessionId).toBeUndefined();
    expect(lookupTranscript).toHaveBeenCalledWith(SESSION, { dir: '/work' });
    expect(q.prompts).toEqual(['give me json']);
    q.feed(init());
    q.feed(text('thinking'));
    q.feed(ok({ structured_output: { answer: 'forty-two' } }));
    await flush();
    const [done] = completions(events);
    expect(done!.promptId).toBe('p1');
    expect(done!.success).toBe(true);
    expect(done!.error).toBe('');
    expect(toJson(ValueSchema, done!.structuredOutput!)).toEqual({ answer: 'forty-two' });
    await runner.stop();
  });

  it('starts the session under its id when it has no transcript yet', async () => {
    const { runner, fake } = makeRunner({ session: { id: SESSION, resume: false } }, []);
    void runner.start();
    runner.prompt('p1', 'first and structured', { outputSchema: SCHEMA });
    await flush();
    expect(fake.queries[1]!.options.sessionId).toBe(SESSION);
    expect(fake.queries[1]!.options.resume).toBeUndefined();
    await runner.stop();
  });

  it('resumes the session id the SDK picked when Huddle named none', async () => {
    const { runner, fake } = makeRunner({ session: undefined });
    void runner.start();
    runner.prompt('p0', 'plain');
    fake.queries[0]!.feed({ ...init(), session_id: 'sdk-picked' });
    fake.queries[0]!.feed(ok());
    await flush();
    runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
    await flush();
    expect(fake.queries[1]!.options.resume).toBe('sdk-picked');
    await runner.stop();
  });

  it('tells the mapper the replaced query ended before the next one starts (IMM-2205)', async () => {
    const mapper = new Mapper({ model: 'm', provider: 'p', now: () => new Date(1_700_000_000_000), newTurnId: countedTurnIds() });
    const ended = vi.spyOn(mapper, 'queryEnded');
    const fake = fakeQueries();
    let endedAtSecondLaunch = -1;
    const queryFn: typeof fake.queryFn = (params) => {
      if (fake.queries.length === 1) endedAtSecondLaunch = ended.mock.calls.length;
      return fake.queryFn(params);
    };
    const runner = new Runner(mapper, { cwd: '/work', session: { id: SESSION, resume: false }, lookupTranscript: vi.fn(async () => [{}]) }, () => undefined, queryFn);
    void runner.start();
    runner.prompt('p1', 'give me json', { outputSchema: SCHEMA });
    await flush();
    expect(fake.queries).toHaveLength(2);
    expect(endedAtSecondLaunch).toBe(1);
    await runner.stop();
  });

  it('does not replace the query while a prompt it was sent has not started its turn (IMM-2209)', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'plain');
    await flush();
    const q0 = fake.queries[0]!;
    q0.feed(init());
    q0.feed(text('a'));
    q0.feed(ok());
    await flush();
    // p2 goes in at once, and p3 needs another format: no turn is open yet,
    // but p2 is in flight, so replacing the query now would end it.
    runner.prompt('p2', 'plain again');
    runner.prompt('p3', 'structured', { outputSchema: SCHEMA });
    await flush();
    expect(q0.prompts).toEqual(['plain', 'plain again']);
    expect(fake.queries).toHaveLength(1);
    q0.feed(text('b'));
    q0.feed(ok());
    await flush();
    expect(fake.queries).toHaveLength(2);
    expect(fake.queries[1]!.prompts).toEqual(['structured']);
    expect(completions(events).map((c) => [c.promptId, c.success])).toEqual([
      ['p1', true],
      ['p2', true],
    ]);
    await runner.stop();
  });

  it('waits for the open turn before replacing the query, and reuses a query for the same schema', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'plain');
    runner.prompt('p2', 'structured', { outputSchema: SCHEMA });
    await flush();
    // p1 is in flight: the structured prompt waits.
    expect(fake.queries).toHaveLength(1);
    expect(fake.queries[0]!.prompts).toEqual(['plain']);
    fake.queries[0]!.feed(init());
    fake.queries[0]!.feed(text('a'));
    fake.queries[0]!.feed(ok());
    await flush();
    expect(fake.queries).toHaveLength(2);
    const q = fake.queries[1]!;
    q.feed(init());
    q.feed(ok({ structured_output: { answer: 'one' } }));
    await flush();
    // Same schema, keys in another order: the same query takes it.
    runner.prompt('p3', 'again', { outputSchema: { additionalProperties: false, required: ['answer'], properties: { answer: { type: 'string' } }, type: 'object' } });
    await flush();
    expect(fake.queries).toHaveLength(2);
    expect(q.prompts).toEqual(['structured', 'again']);
    q.feed(ok({ structured_output: { answer: 'two' } }));
    await flush();
    // Back to unstructured: a plain query again, resumed.
    runner.prompt('p4', 'plain again');
    await flush();
    expect(fake.queries).toHaveLength(3);
    expect(fake.queries[1]!.closed()).toBe(true);
    expect(fake.queries[2]!.options.outputFormat).toBeUndefined();
    expect(fake.queries[2]!.options.resume).toBe(SESSION);
    expect(fake.queries[2]!.prompts).toEqual(['plain again']);
    expect(completions(events).map((c) => [c.promptId, c.success, c.structuredOutput ? toJson(ValueSchema, c.structuredOutput) : null])).toEqual([
      ['p1', true, null],
      ['p2', true, { answer: 'one' }],
      ['p3', true, { answer: 'two' }],
    ]);
    await runner.stop();
  });

  it('waits for a turn the SDK started on its own before replacing the query', async () => {
    const { runner, fake } = makeRunner();
    void runner.start();
    const q0 = fake.queries[0]!;
    q0.feed(init());
    // A background task's notification: a turn with no prompt in flight.
    q0.feed(text('a task finished'));
    await flush();
    runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
    await flush();
    expect(fake.queries).toHaveLength(1);
    q0.feed(ok());
    await flush();
    expect(fake.queries).toHaveLength(2);
    expect(fake.queries[1]!.prompts).toEqual(['structured']);
    await runner.stop();
  });

  it('maps error_max_structured_output_retries to a failed turn with STRUCTURED_OUTPUT_RETRIES', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'json please', { outputSchema: SCHEMA });
    await flush();
    const q = fake.queries[1]!;
    q.feed(init());
    const detail = "Failed to provide valid structured output after 5 attempts: root: must have required property 'answer'";
    q.feed({ type: 'result', subtype: 'error_max_structured_output_retries', is_error: true, errors: [detail] });
    await flush();
    const [done] = completions(events);
    expect(done!.success).toBe(false);
    expect(done!.failure).toBe(TurnFailure.STRUCTURED_OUTPUT_RETRIES);
    expect(done!.error).toBe(`${STRUCTURED_RETRIES_REASON}: ${detail}`);
    expect(done!.structuredOutput).toBeUndefined();
    // The main agent goes idle; the turn does not hang.
    const states = events.flatMap((e) => (e.kind.case === 'stateChanged' && e.agentId === 'main' ? [(e.kind.value as StateChanged).state] : []));
    expect(states.at(-1)).toBe(AgentState.IDLE);
    await runner.stop();
  });

  it('fails a structured turn that ends without a structured reply, never as an unstructured success', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'json please', { outputSchema: SCHEMA });
    await flush();
    fake.queries[1]!.feed(init());
    fake.queries[1]!.feed(text('here is some prose instead'));
    fake.queries[1]!.feed(ok({ result: 'here is some prose instead' }));
    await flush();
    const [done] = completions(events);
    expect(done!.success).toBe(false);
    expect(done!.error).toBe(NO_STRUCTURED_OUTPUT_REASON);
    expect(done!.failure).toBe(TurnFailure.UNSPECIFIED);
    await runner.stop();
  });

  it('fails the turn with the SDK reason when the structured query fails to start, and the session goes on', async () => {
    const { runner, events, fake, onError } = makeRunner();
    const sessionDone = vi.fn();
    void runner.start().then(sessionDone);
    runner.prompt('p1', 'json please', { outputSchema: { type: 'object', properties: { a: { type: 'string', pattern: '(?i)abc' } } } });
    await flush();
    const failure = new Error(
      'Claude Code process exited with code 1. stderr: Error: --json-schema is not a valid JSON Schema: Invalid regular expression: unrecognized character after (?',
    );
    fake.queries[1]!.fail(failure);
    await flush();
    const [done] = completions(events);
    expect(done!.promptId).toBe('p1');
    expect(done!.success).toBe(false);
    expect(done!.error).toBe(`${STRUCTURED_QUERY_FAILED_REASON}: ${failure.message}`);
    expect(onError).toHaveBeenCalledWith(failure);
    // An unstructured query takes over, resumed, and the session has not ended.
    expect(fake.queries).toHaveLength(3);
    expect(fake.queries[2]!.options.outputFormat).toBeUndefined();
    expect(sessionDone).not.toHaveBeenCalled();
    expect(events.some((e) => e.kind.case === 'agentFinished' && e.agentId === 'main')).toBe(false);
    runner.prompt('p2', 'plain');
    await flush();
    expect(fake.queries[2]!.prompts).toEqual(['plain']);
    await runner.stop();
    expect(sessionDone).toHaveBeenCalled();
  });

  it('fails a structured turn whose query ends without a result', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'json please', { outputSchema: SCHEMA });
    await flush();
    fake.queries[1]!.feed(init());
    fake.queries[1]!.feed(text('working'));
    fake.queries[1]!.handle.close();
    await flush();
    const [done] = completions(events);
    expect(done!.success).toBe(false);
    expect(done!.error).toContain(STRUCTURED_QUERY_FAILED_REASON);
    expect(fake.queries).toHaveLength(3);
    await runner.stop();
  });

  it('leaves a turn the SDK starts on its own unstructured, even in a structured query', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'json please', { outputSchema: SCHEMA });
    await flush();
    const q = fake.queries[1]!;
    q.feed(init());
    q.feed(ok({ structured_output: { answer: 'x' } }));
    // A background task's notification starts a turn with no prompt.
    q.feed(text('the task finished'));
    q.feed(ok());
    await flush();
    const [, unprompted] = completions(events);
    expect(unprompted!.promptId).toBe('');
    expect(unprompted!.success).toBe(true);
    expect(unprompted!.error).toBe('');
    await runner.stop();
  });

  it('fails a schema whose root is not an object without starting a query', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'a string please', { outputSchema: { type: 'string' } });
    await flush();
    expect(fake.queries).toHaveLength(1);
    const [done] = completions(events);
    expect(done!.promptId).toBe('p1');
    expect(done!.success).toBe(false);
    expect(done!.error).toBe(ROOT_NOT_OBJECT_REASON);
    runner.prompt('p2', 'plain');
    await flush();
    expect(fake.queries[0]!.prompts).toEqual(['plain']);
    await runner.stop();
  });

  it("does not end the session when the replaced query's stream throws on the way out", async () => {
    const { runner, fake, onError } = makeRunner();
    const sessionDone = vi.fn();
    void runner.start().then(sessionDone);
    runner.prompt('p1', 'json please', { outputSchema: SCHEMA });
    await flush();
    fake.queries[1]!.feed({ type: 'result', subtype: 'error_max_structured_output_retries', is_error: true, errors: ['x'] });
    await flush();
    // Closing the structured query: the SDK throws after an error result.
    fake.queries[1]!.failOnClose(new Error('Claude Code returned an error result: x'));
    runner.prompt('p2', 'plain');
    await flush();
    expect(fake.queries).toHaveLength(3);
    expect(sessionDone).not.toHaveBeenCalled();
    // Reported (main logs it), not dropped, and not a session failure.
    expect(onError).toHaveBeenCalledTimes(1);
    expect(String(onError.mock.calls[0]![0])).toContain('the SDK query failed while closing: Claude Code returned an error result: x');
    await runner.stop();
  });

  it('ends the session as before when the unstructured query ends on its own', async () => {
    const { runner, fake } = makeRunner();
    const sessionDone = vi.fn();
    void runner.start().then(sessionDone);
    fake.queries[0]!.handle.close();
    await flush();
    expect(sessionDone).toHaveBeenCalled();
    expect(fake.queries).toHaveLength(1);
  });

  it('stops during a structured turn without starting another query', async () => {
    const { runner, events, fake } = makeRunner();
    const done = runner.start();
    runner.prompt('p1', 'json please', { outputSchema: SCHEMA });
    await flush();
    await runner.stop();
    await done;
    expect(fake.queries).toHaveLength(2);
    expect(fake.queries[1]!.closed()).toBe(true);
    const finished = events.find((e) => e.kind.case === 'agentFinished' && e.agentId === 'main');
    expect((finished?.kind.value as AgentFinished | undefined)?.state).toBe(AgentState.STOPPED);
  });

  it('waits for the turn the CLI runs on a finished background task, not just its bookend, before replacing the query', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    const q0 = fake.queries[0]!;
    spawnBackground(runner, q0);
    await flush();
    runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
    await flush();
    // Replacing q0 now would kill sub1: the prompt waits, and main says so.
    expect(fake.queries).toHaveLength(1);
    expect(finishedOf(events, 'sub1')).toBeUndefined();
    const waiting = events.filter((e) => e.kind.case === 'stateChanged' && e.agentId === 'main').at(-1)!.kind.value as StateChanged;
    expect(waiting).toMatchObject({ state: AgentState.IDLE, reason: `${SWAP_WAITING_REASON}: 1 sub-agent is still running, the agent has not handed its turn over yet` });
    // The bookend and the level both say sub1 is done, but the CLI has yet to
    // hand its result to main in a turn of its own (B1): still no swap.
    q0.feed({ type: 'system', subtype: 'task_notification', task_id: 'sub1', status: 'completed', summary: 'done' });
    q0.feed(bgTasks());
    await flush();
    expect(fake.queries).toHaveLength(1);
    expect(q0.closed()).toBe(false);
    // The notification turn runs and ends; then the CLI goes idle.
    q0.feed(text('main read the result'));
    q0.feed(ok());
    await flush();
    expect(fake.queries).toHaveLength(2);
    expect(fake.queries[1]!.prompts).toEqual(['structured']);
    // That turn reached Huddle whole, before the swap.
    expect(events.some((e) => e.kind.case === 'message' && e.agentId === 'main' && (e.kind.value as { text: string }).text === 'main read the result')).toBe(true);
    expect(completions(events).map((c) => [c.promptId, c.success])).toEqual([['p0', true], ['', true]]);
    // The CLI finished sub1, cleanly; the swap reported nothing for it.
    expect(events.filter((e) => e.kind.case === 'agentFinished' && e.agentId === 'sub1')).toHaveLength(1);
    expect(finishedOf(events, 'sub1')).toMatchObject({ state: AgentState.STOPPED, error: '' });
    await runner.stop();
  });

  it('waits for the notification turn of a background shell task that ends while the CLI reads idle', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    const q0 = fake.queries[0]!;
    runner.prompt('p0', 'start a shell');
    q0.feed(init());
    q0.feed(bgTasks('local_bash'));
    q0.feed(ok());
    await flush();
    // Measured: the CLI says idle with the shell still running.
    runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
    await flush();
    expect(fake.queries).toHaveLength(1);
    // The shell ends: the set shrinks at once, but the CLI says running
    // only when the notification turn starts. Swapping here lost main's
    // reply to the result (round 3, B1).
    q0.feed({ type: 'system', subtype: 'task_notification', task_id: 'bg0', status: 'completed', summary: 'done' });
    q0.feed(bgTasks());
    await flush();
    expect(fake.queries).toHaveLength(1);
    expect(q0.closed()).toBe(false);
    q0.feed({ type: 'system', subtype: 'session_state_changed', state: 'running', session_id: SESSION });
    q0.feed(text('main read the shell output'));
    q0.feed(ok());
    await flush();
    expect(fake.queries).toHaveLength(2);
    expect(events.some((e) => e.kind.case === 'message' && e.agentId === 'main' && (e.kind.value as { text: string }).text === 'main read the shell output')).toBe(true);
    await runner.stop();
  });

  it('holds a structured prompt sent between a background shell ending and its notification turn starting', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    const q0 = fake.queries[0]!;
    runner.prompt('p0', 'start a shell');
    q0.feed(init());
    q0.feed(bgTasks('local_bash'));
    q0.feed(ok());
    await flush();
    // The shell ends while the CLI reads idle: the set shrinks, and running
    // comes about 30 ms later. A prompt sent in that gap must not swap.
    q0.feed(bgTasks());
    await flush();
    runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
    await flush();
    expect(fake.queries).toHaveLength(1);
    expect(q0.closed()).toBe(false);
    q0.feed({ type: 'system', subtype: 'session_state_changed', state: 'running', session_id: SESSION });
    q0.feed(text('main read the shell output'));
    q0.feed(ok());
    await flush();
    expect(fake.queries).toHaveLength(2);
    expect(events.some((e) => e.kind.case === 'message' && e.agentId === 'main' && (e.kind.value as { text: string }).text === 'main read the shell output')).toBe(true);
    await runner.stop();
  });

  it('counts a query quiet again SETTLE_MS after a task ends with no notification turn', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      const { runner, events, fake } = makeRunner();
      void runner.start();
      const q0 = fake.queries[0]!;
      runner.prompt('p0', 'start a shell');
      q0.feed(init());
      q0.feed(bgTasks('local_bash'));
      q0.feed(ok());
      await flush();
      runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
      await flush();
      q0.feed(bgTasks());
      await flush();
      vi.advanceTimersByTime(SETTLE_MS - 1);
      await flush();
      expect(fake.queries).toHaveLength(1);
      const waiting = events.filter((e) => e.kind.case === 'stateChanged' && e.agentId === 'main').at(-1)!.kind.value as StateChanged;
      expect(waiting.reason).toBe(`${SWAP_WAITING_REASON}: 1 shell task is still running`);
      vi.advanceTimersByTime(1);
      await flush();
      expect(fake.queries).toHaveLength(2);
      await runner.stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it('trusts running over the settle bound: only a task leaving an idle query settles', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      const { runner, fake } = makeRunner();
      void runner.start();
      const q0 = fake.queries[0]!;
      spawnBackground(runner, q0);
      await flush();
      runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
      await flush();
      // The background-agent loop: running, and the last agent leaves.
      q0.feed({ type: 'system', subtype: 'session_state_changed', state: 'running', session_id: SESSION });
      q0.feed(bgTasks());
      await flush();
      vi.advanceTimersByTime(SETTLE_MS * 3);
      await flush();
      expect(fake.queries).toHaveLength(1);
      q0.feed(text('main read the result'));
      q0.feed(ok());
      await flush();
      expect(fake.queries).toHaveLength(2);
      await runner.stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it('treats a resumed first query as busy until it says idle, as it may run a redelivered notice on its own', async () => {
    const { runner, fake } = makeRunner({ session: { id: SESSION, resume: true } });
    void runner.start();
    const q0 = fake.queries[0]!;
    runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
    await flush();
    expect(fake.queries).toHaveLength(1);
    // Measured: the resumed CLI redelivers a stopped task's notice and runs it.
    q0.feed({ type: 'system', subtype: 'task_notification', task_id: 'old', status: 'stopped', summary: 'x' });
    q0.feed({ type: 'system', subtype: 'session_state_changed', state: 'running', session_id: SESSION });
    await flush();
    // Running on its own, never sent a prompt: still not quiet.
    expect(fake.queries).toHaveLength(1);
    q0.feed(text('main took up the old notice'));
    q0.feed(ok());
    await flush();
    expect(fake.queries).toHaveLength(2);
    expect(fake.queries[1]!.prompts).toEqual(['structured']);
    await runner.stop();
  });

  it('keeps the structured reply of a prompt sent into a resumed query that first answers a redelivered notice (IMM-2196)', async () => {
    // PR #103's measured case: after a Monitor timed out, every resumed query
    // redelivers its stopped notice and answers it with a result that made
    // no API call and carries no stamp, before the prompt's own turn.
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'json please', { outputSchema: SCHEMA });
    await flush();
    const q = fake.queries[1]!;
    expect(q.options.resume).toBe(SESSION);
    q.feed(init());
    q.feed({ type: 'system', subtype: 'task_notification', task_id: 'old', status: 'stopped', summary: 'watch long' });
    q.feed(ok({ num_turns: 0 }));
    await flush();
    expect(completions(events)).toEqual([]);
    q.feed(text('here it is'));
    q.feed(ok({ structured_output: { answer: 'forty-two' } }));
    await flush();
    const [done, ...rest] = completions(events);
    expect(rest).toEqual([]);
    expect(done!.promptId).toBe('p1');
    expect(done!.success).toBe(true);
    expect(toJson(ValueSchema, done!.structuredOutput!)).toEqual({ answer: 'forty-two' });
    // p1's turn is what completed, so the next prompt of the format goes in.
    runner.prompt('p2', 'more json', { outputSchema: SCHEMA });
    await flush();
    expect(q.prompts).toEqual(['json please', 'more json']);
    await runner.stop();
  });

  it('counts a resumed first query quiet after SETTLE_MS of silence', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      const { runner, fake } = makeRunner({ session: { id: SESSION, resume: true } });
      void runner.start();
      runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
      await flush();
      vi.advanceTimersByTime(SETTLE_MS - 1);
      await flush();
      expect(fake.queries).toHaveLength(1);
      vi.advanceTimersByTime(1);
      await flush();
      expect(fake.queries).toHaveLength(2);
      await runner.stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it('names the settling in the reason when the wait runs out during it', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      const { runner, events } = makeRunner({ session: { id: SESSION, resume: true }, swapWaitMs: 1000 });
      void runner.start();
      runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
      await flush();
      vi.advanceTimersByTime(1000);
      await flush();
      expect(completions(events)[0]!.error).toBe(`${SWAP_WAIT_REASON} (waited 1000 ms: the resumed session may still deliver a notice from before)`);
      await runner.stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it('lets only the latest settling end it, never an older bound', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      const { runner, fake } = makeRunner({ session: { id: SESSION, resume: true } });
      void runner.start();
      const q0 = fake.queries[0]!;
      // Resumed: settling from t=0. A plain prompt runs; the CLI idles.
      runner.prompt('p0', 'start a shell');
      q0.feed(init());
      q0.feed(bgTasks('local_bash'));
      q0.feed(ok());
      await flush();
      vi.advanceTimersByTime(SETTLE_MS * 0.6);
      // The shell ends at t=6 s: a new settling, to t=16 s.
      q0.feed(bgTasks());
      await flush();
      runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
      await flush();
      // t=10 s: the first bound comes due and must not end the second.
      vi.advanceTimersByTime(SETTLE_MS * 0.5);
      await flush();
      expect(fake.queries).toHaveLength(1);
      vi.advanceTimersByTime(SETTLE_MS * 0.5);
      await flush();
      expect(fake.queries).toHaveLength(2);
      await runner.stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it('counts a fresh first query quiet at once: the CLI says nothing before its first prompt', async () => {
    const { runner, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
    await flush();
    expect(fake.queries).toHaveLength(2);
    await runner.stop();
  });

  it('ignores an ambient background task', async () => {
    const { runner, fake } = makeRunner();
    void runner.start();
    const q0 = fake.queries[0]!;
    runner.prompt('p0', 'plain');
    q0.feed(init());
    q0.feed({ type: 'system', subtype: 'background_tasks_changed', tasks: [{ task_id: 'w', task_type: 'monitor', description: 'd', ambient: true }] });
    q0.feed(ok());
    q0.feed(idleState());
    await flush();
    runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
    await flush();
    expect(fake.queries).toHaveLength(2);
    await runner.stop();
  });

  describe('background tasks on the wire (IMM-2926)', () => {
    const reported = (events: AgentEvent[]) =>
      events.flatMap((e) => (e.kind.case === 'backgroundTasksChanged' ? [(e.kind.value as BackgroundTasksChanged).tasks.map((t) => [t.taskId, t.kind])] : []));

    it('reports the live list as the CLI changes it, ambient tasks left out', async () => {
      const { runner, events, fake } = makeRunner();
      void runner.start();
      const q0 = fake.queries[0]!;
      runner.prompt('p0', 'plain');
      q0.feed(init());
      q0.feed(ok());
      q0.feed(bgTasks('local_bash'));
      q0.feed({ type: 'system', subtype: 'background_tasks_changed', tasks: [{ task_id: 'bg0', task_type: 'local_bash', description: 'd' }, { task_id: 'w', task_type: 'monitor', description: 'd', ambient: true }] });
      q0.feed(bgTasks());
      await flush();
      expect(reported(events)).toEqual([[['bg0', BackgroundTaskKind.SHELL]], []]);
      await runner.stop();
    });

    it('clears the list when the query that reported it ends', async () => {
      const { runner, events, fake } = makeRunner();
      void runner.start();
      const q0 = fake.queries[0]!;
      runner.prompt('p0', 'plain');
      q0.feed(init());
      q0.feed(ok());
      q0.feed(bgTasks('local_bash', 'monitor'));
      await flush();
      expect(reported(events)).toHaveLength(1);
      await runner.stop();
      expect(reported(events)).toEqual([
        [['bg0', BackgroundTaskKind.SHELL], ['bg1', BackgroundTaskKind.MONITOR]],
        [],
      ]);
    });

    it('a swap clears the old query\'s list and the new query reports its own', async () => {
      const { runner, events, fake } = makeRunner();
      void runner.start();
      const q0 = fake.queries[0]!;
      runner.prompt('p0', 'plain');
      q0.feed(init());
      q0.feed(ok());
      q0.feed(bgTasks('local_bash'));
      q0.feed(bgTasks());
      q0.feed(idleState());
      await flush();
      runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
      await flush();
      expect(fake.queries).toHaveLength(2);
      fake.queries[1]!.feed(init());
      fake.queries[1]!.feed(bgTasks('monitor'));
      await flush();
      expect(reported(events)).toEqual([[['bg0', BackgroundTaskKind.SHELL]], [], [['bg0', BackgroundTaskKind.MONITOR]]]);
      await runner.stop();
      expect(reported(events).at(-1)).toEqual([]);
    });
  });

  it('does not map session_state_changed, so main is not reported waiting for a sub-agent call', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    const q0 = fake.queries[0]!;
    runner.prompt('p0', 'plain');
    q0.feed(init());
    q0.feed(ok());
    await flush();
    q0.feed({ type: 'system', subtype: 'session_state_changed', state: 'requires_action', session_id: SESSION });
    await flush();
    const mainStates = events.flatMap((e) => (e.kind.case === 'stateChanged' && e.agentId === 'main' ? [(e.kind.value as StateChanged).state] : []));
    expect(mainStates).not.toContain(AgentState.AWAITING_PERMISSION);
    await runner.stop();
  });

  it('waits with no bound by default while background work runs, then swaps once it is over (IMM-2201)', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      const { runner, events, fake } = makeRunner();
      void runner.start();
      const q0 = fake.queries[0]!;
      spawnBackground(runner, q0);
      await flush();
      runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
      await flush();
      // No swap wait timer: the old default bound was 10.5 minutes.
      expect(vi.getTimerCount()).toBe(0);
      vi.advanceTimersByTime(24 * 60 * 60 * 1000);
      await flush();
      expect(completions(events).map((c) => c.promptId)).toEqual(['p0']);
      expect(fake.queries).toHaveLength(1);
      const waiting = events.flatMap((e) => (e.kind.case === 'stateChanged' && e.agentId === 'main' ? [(e.kind.value as StateChanged).reason] : []));
      expect(waiting.filter((r) => r.startsWith(SWAP_WAITING_REASON))).toHaveLength(1);
      // The work ends: the CLI reports the task gone, main reads the result
      // and hands its turn over, and the prompt goes in a query of its own.
      q0.feed({ type: 'system', subtype: 'task_notification', task_id: 'sub1', status: 'completed', summary: 'done' });
      q0.feed(bgTasks());
      q0.feed(text('main read the result'));
      q0.feed(ok());
      q0.feed(idleState());
      await flush();
      vi.advanceTimersByTime(SETTLE_MS);
      await flush();
      expect(fake.queries).toHaveLength(2);
      fake.queries[1]!.feed(init());
      fake.queries[1]!.feed(ok({ structured_output: { answer: 'x' } }));
      await flush();
      expect(completions(events).find((c) => c.promptId === 'p1')?.success).toBe(true);
      await runner.stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it('fails a prompt waiting with no bound when the session query dies (IMM-2201)', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    const q0 = fake.queries[0]!;
    spawnBackground(runner, q0);
    await flush();
    runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
    await flush();
    q0.fail(new Error('process exited'));
    await flush();
    const p1 = completions(events).find((c) => c.promptId === 'p1');
    expect(p1?.success).toBe(false);
  });

  it('fails the waiting prompt, not the running work, when the query stays busy for the whole wait', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      const { runner, events, fake } = makeRunner({ swapWaitMs: 1000 });
      void runner.start();
      const q0 = fake.queries[0]!;
      spawnBackground(runner, q0);
      await flush();
      runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
      await flush();
      vi.advanceTimersByTime(999);
      await flush();
      expect(completions(events)).toHaveLength(1);
      vi.advanceTimersByTime(1);
      await flush();
      const failed = completions(events)[1]!;
      expect(failed.promptId).toBe('p1');
      expect(failed.success).toBe(false);
      expect(failed.error).toBe(`${SWAP_WAIT_REASON} (waited 1000 ms: 1 sub-agent is still running, the agent has not handed its turn over yet)`);
      // sub1 runs on in the query that was never replaced.
      expect(fake.queries).toHaveLength(1);
      expect(q0.closed()).toBe(false);
      expect(finishedOf(events, 'sub1')).toBeUndefined();
      runner.prompt('p2', 'plain');
      await flush();
      expect(q0.prompts).toEqual(['spawn', 'plain']);
      await runner.stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it('fails the waiting prompt with a turn of its own when the wait runs out inside the notice turn (IMM-2196)', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      const { runner, events, fake } = makeRunner({ swapWaitMs: 1000 });
      void runner.start();
      const q0 = fake.queries[0]!;
      spawnBackground(runner, q0);
      await flush();
      runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
      await flush();
      // The sub-agent finishes and the CLI opens its own turn to report it.
      q0.feed({ type: 'system', subtype: 'task_notification', task_id: 'sub1', status: 'completed', summary: 'done' });
      q0.feed(text('the sub-agent is done, reading its report'));
      await flush();
      vi.advanceTimersByTime(1000);
      await flush();
      const started = events.filter((e) => e.kind.case === 'turnStarted').map((e) => e.kind.value as { turnId: string; promptId: string });
      const p1Start = started.find((t) => t.promptId === 'p1');
      expect(p1Start).toBeDefined();
      const p1Done = completions(events).find((c) => c.promptId === 'p1')!;
      expect(p1Done.success).toBe(false);
      expect(p1Done.turnId).toBe(p1Start!.turnId);
      expect(p1Done.error.startsWith(SWAP_WAIT_REASON)).toBe(true);
      // The notice turn is still open and still unprompted.
      const unprompted = started.filter((t) => t.promptId === '');
      expect(unprompted).toHaveLength(1);
      expect(unprompted[0]!.turnId).not.toBe(p1Start!.turnId);
      expect(completions(events).some((c) => c.turnId === unprompted[0]!.turnId)).toBe(false);
      await runner.stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it('caps the wait at what setTimeout honours, so a huge bound does not fire at once', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      const { runner, events, fake } = makeRunner({ swapWaitMs: 99_999_999_999 });
      void runner.start();
      spawnBackground(runner, fake.queries[0]!);
      await flush();
      runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
      await flush();
      vi.advanceTimersByTime(2_147_483_646);
      await flush();
      expect(completions(events)).toHaveLength(1);
      vi.advanceTimersByTime(1);
      await flush();
      expect(completions(events)[1]!.promptId).toBe('p1');
      await runner.stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it('clears the wait when the work ends in time, so the bound never fires', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      const { runner, events, fake } = makeRunner({ swapWaitMs: 1000 });
      void runner.start();
      const q0 = fake.queries[0]!;
      spawnBackground(runner, q0);
      await flush();
      runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
      await flush();
      q0.feed({ type: 'system', subtype: 'task_notification', task_id: 'sub1', status: 'completed', summary: 'done' });
      q0.feed(bgTasks());
      q0.feed(text('main read the result'));
      q0.feed(ok());
      await flush();
      fake.queries[1]!.feed(init());
      fake.queries[1]!.feed(ok({ structured_output: { answer: 'x' } }));
      await flush();
      // One timer is left: the resumed structured query's settle bound. A
      // second would be the swap wait, which the swap must have cleared.
      expect(vi.getTimerCount()).toBe(1);
      vi.advanceTimersByTime(5000);
      await flush();
      expect(completions(events).map((c) => [c.promptId, c.success])).toEqual([['p0', true], ['', true], ['p1', true]]);
      expect(fake.queries[1]!.prompts).toEqual(['structured']);
      await runner.stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it('waits for a held question before replacing the query, and moves on when it is answered', async () => {
    const { runner, events, fake } = makeRunner({ askPermission: true });
    void runner.start();
    const q0 = fake.queries[0]!;
    runner.prompt('p0', 'plain');
    q0.feed(init());
    q0.feed(ok());
    await flush();
    const questions = [{ question: 'Which?', header: 'H', options: [{ label: 'A', description: 'a' }, { label: 'B', description: 'b' }], multiSelect: false }];
    const held = canUseOf(q0)('AskUserQuestion', { questions }, { signal: new AbortController().signal, toolUseID: 'q1', agentID: 'sub9' });
    await flush();
    runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
    await flush();
    expect(fake.queries).toHaveLength(1);
    const asked = events.find((e) => e.kind.case === 'questionAsked')!.kind.value as { requestId: string };
    expect(runner.resolveQuestion(asked.requestId, { replies: [{ selected: ['A'], custom: '', discuss: false }] })).toBe(true);
    await held;
    await flush();
    expect(fake.queries).toHaveLength(2);
    await runner.stop();
  });

  it('waits for a held permission call before replacing the query, and moves on when it is decided', async () => {
    const { runner, events, fake } = makeRunner({ askPermission: true });
    void runner.start();
    const q0 = fake.queries[0]!;
    runner.prompt('p0', 'plain');
    q0.feed(init());
    q0.feed(ok());
    await flush();
    // A background sub-agent's call held after the turn ended.
    const held = canUseOf(q0)('NotARealTool', {}, { signal: new AbortController().signal, toolUseID: 't1', agentID: 'sub9' });
    await flush();
    runner.prompt('p1', 'structured', { outputSchema: SCHEMA });
    await flush();
    expect(fake.queries).toHaveLength(1);
    const requested = events.find((e) => e.kind.case === 'permissionRequested')!.kind.value as PermissionRequested;
    expect(runner.resolvePermission(requested.requestId, { allow: false, message: 'no' })).toBe(true);
    expect(await held).toMatchObject({ behavior: 'deny' });
    await flush();
    expect(fake.queries).toHaveLength(2);
    expect(fake.queries[1]!.prompts).toEqual(['structured']);
    await runner.stop();
  });

  it('when a structured query dies, cancels its held calls and fails its sub-agents with a reason', async () => {
    const { runner, events, fake } = makeRunner({ askPermission: true });
    void runner.start();
    runner.prompt('p1', 'json please', { outputSchema: SCHEMA });
    await flush();
    const q1 = fake.queries[1]!;
    q1.feed(init());
    q1.feed({ type: 'assistant', parent_tool_use_id: null, message: { content: [{ type: 'tool_use', id: 'call_a', name: 'Agent', input: {} }] } });
    q1.feed({ type: 'system', subtype: 'task_started', task_id: 'sub1', tool_use_id: 'call_a', subagent_type: 'general-purpose' });
    await flush();
    const held = canUseOf(q1)('NotARealTool', {}, { signal: new AbortController().signal, toolUseID: 't1', agentID: 'sub1' });
    await flush();
    q1.fail(new Error('process exited'));
    await flush();
    // Read the event before awaiting the call, so a call never cancelled
    // fails this assertion rather than hanging the test.
    const resolved = events.find((e) => e.kind.case === 'permissionResolved')?.kind.value as PermissionResolved | undefined;
    expect(resolved?.outcome).toBe(PermissionOutcome.CANCELLED);
    expect(await held).toMatchObject({ behavior: 'deny' });
    expect(finishedOf(events, 'sub1')).toMatchObject({ state: AgentState.FAILED, error: SUBAGENT_QUERY_ENDED_REASON });
    const [done] = completions(events);
    expect(done!.success).toBe(false);
    expect(done!.error).toBe(`${STRUCTURED_QUERY_FAILED_REASON}: process exited`);
    expect(fake.queries).toHaveLength(3);
    await runner.stop();
  });

  it('when a structured query dies but the session lives, withdraws its pending dispatch requests (IMM-2659)', async () => {
    const cancels: string[] = [];
    const broker = new DispatchBroker(() => true, undefined, (id) => (cancels.push(id), true));
    const { runner, fake } = makeRunner({ dispatch: broker });
    void runner.start();
    runner.prompt('p1', 'json please', { outputSchema: SCHEMA });
    await flush();
    const call = broker.dispatch({ prompt: 'go' }, 't1');
    fake.queries[1]!.fail(new Error('process exited'));
    await flush();
    expect(await Promise.race([call, Promise.resolve('PENDING' as const)])).toMatchObject({ ok: false });
    expect(cancels).toHaveLength(1);
    expect(broker.size()).toBe(0);
    await runner.stop();
  });

  it('when the whole session ends with its query, sends no dispatch cancel: the server stops the children with it (IMM-2659)', async () => {
    const cancels: string[] = [];
    const broker = new DispatchBroker(() => true, undefined, (id) => (cancels.push(id), true));
    const { runner, fake } = makeRunner({ dispatch: broker });
    void runner.start();
    const call = broker.dispatch({ prompt: 'go' }, 't1');
    fake.queries[0]!.fail(new Error('process exited'));
    await flush();
    expect(await Promise.race([call, Promise.resolve('PENDING' as const)])).toMatchObject({ ok: false });
    expect(cancels).toEqual([]);
  });

  it('fails a structured prompt whose query() throws at once, without starting it again', async () => {
    const fake = fakeQueries();
    let calls = 0;
    const queryFn: QueryFn = (params) => {
      calls += 1;
      if (calls === 2) throw new Error('spawn failed');
      return fake.queryFn(params);
    };
    const events: AgentEvent[] = [];
    const mapper = new Mapper({ model: 'm', provider: 'p', now: () => new Date(1_700_000_000_000), newTurnId: countedTurnIds() });
    const onError = vi.fn();
    const runner = new Runner(mapper, { cwd: '/work', session: { id: SESSION, resume: false }, lookupTranscript: async () => [{}], onError }, (ev) => events.push(ev), queryFn);
    const sessionDone = vi.fn();
    void runner.start().then(sessionDone);
    runner.prompt('p1', 'json please', { outputSchema: SCHEMA });
    await flush();
    await flush();
    const [done] = completions(events);
    expect(done!.promptId).toBe('p1');
    expect(done!.success).toBe(false);
    expect(done!.error).toBe(`${STRUCTURED_QUERY_FAILED_REASON}: spawn failed`);
    // q0, the throw, then one unstructured query: no loop.
    expect(calls).toBe(3);
    expect(fake.queries[1]!.options.outputFormat).toBeUndefined();
    runner.prompt('p2', 'plain');
    await flush();
    expect(fake.queries[1]!.prompts).toEqual(['plain']);
    expect(sessionDone).not.toHaveBeenCalled();
    await runner.stop();
  });

  it('fails every prompt a structured query was sent when it dies, and runs the next in a new query (IMM-2209)', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'first', { outputSchema: SCHEMA });
    runner.prompt('p2', 'second', { outputSchema: SCHEMA });
    await flush();
    const q1 = fake.queries[1]!;
    // One format, so both went in at once.
    expect(q1.prompts).toEqual(['first', 'second']);
    q1.feed(init());
    q1.fail(new Error('process exited'));
    await flush();
    expect(completions(events).map((c) => [c.promptId, c.success, c.error])).toEqual([
      ['p1', false, `${STRUCTURED_QUERY_FAILED_REASON}: process exited`],
      ['p2', false, `${STRUCTURED_QUERY_FAILED_REASON}: process exited`],
    ]);
    // Nothing was left to run, so the session went back to an unstructured
    // query; p3 then runs in a new query with its format.
    expect(fake.queries).toHaveLength(3);
    expect(fake.queries[2]!.options.outputFormat).toBeUndefined();
    runner.prompt('p3', 'third', { outputSchema: SCHEMA });
    // The resumed query settles until the CLI says idle.
    fake.queries[2]!.feed(idleState());
    await flush();
    expect(fake.queries).toHaveLength(4);
    const q2 = fake.queries[3]!;
    expect(q2.options.outputFormat).toEqual({ type: 'json_schema', schema: SCHEMA });
    expect(q2.prompts).toEqual(['third']);
    q2.feed(init());
    q2.feed(ok({ structured_output: { answer: 'three' } }));
    await flush();
    expect(completions(events).map((c) => [c.promptId, c.success])).toEqual([['p1', false], ['p2', false], ['p3', true]]);
    await runner.stop();
  });
});

/** Run p0 in q to completion, leaving background sub-agent sub1 running. */
function spawnBackground(runner: Runner, q: FakeQuery): void {
  runner.prompt('p0', 'spawn');
  q.feed(init());
  q.feed({ type: 'assistant', parent_tool_use_id: null, message: { content: [{ type: 'tool_use', id: 'call_a', name: 'Agent', input: {} }] } });
  // As measured: the task joins the level before its task_started.
  q.feed(bgTasks('local_agent'));
  q.feed({ type: 'system', subtype: 'task_started', task_id: 'sub1', tool_use_id: 'call_a', subagent_type: 'general-purpose', is_backgrounded: true });
  q.feed(ok());
}

function finishedOf(events: AgentEvent[], agentId: string): AgentFinished | undefined {
  return events.find((e) => e.kind.case === 'agentFinished' && e.agentId === agentId)?.kind.value as AgentFinished | undefined;
}

type CanUse = (n: string, i: Record<string, unknown>, o: Record<string, unknown>) => Promise<unknown>;
function canUseOf(q: FakeQuery): CanUse {
  return q.options.canUseTool as unknown as CanUse;
}

describe('describeTasks', () => {
  it('names sub-agents, shell and monitor tasks for what they are', () => {
    expect(describeTasks([{ type: 'local_agent' }])).toBe('1 sub-agent is still running');
    expect(describeTasks([{ type: 'local_bash' }, { type: 'local_bash' }])).toBe('2 shell tasks are still running');
    expect(describeTasks([{ type: 'local_agent' }, { type: 'local_bash' }, { type: 'monitor' }])).toBe(
      '1 sub-agent, 1 shell task and 1 monitor task are still running',
    );
    expect(describeTasks([{ type: 'workflow' }])).toBe('1 background task is still running');
  });
});

describe('work left running when the session ends', () => {
  it('fails sub-agents with a reason and cancels held calls when the unstructured query ends on its own', async () => {
    const { runner, events, fake } = makeRunner({ askPermission: true });
    const sessionDone = vi.fn();
    void runner.start().then(sessionDone);
    const q0 = fake.queries[0]!;
    spawnBackground(runner, q0);
    await flush();
    const held = canUseOf(q0)('NotARealTool', {}, { signal: new AbortController().signal, toolUseID: 't1', agentID: 'sub1' });
    await flush();
    q0.fail(new Error('process exited'));
    await flush();
    const resolved = events.find((e) => e.kind.case === 'permissionResolved')?.kind.value as PermissionResolved | undefined;
    expect(resolved?.outcome).toBe(PermissionOutcome.CANCELLED);
    expect(await held).toMatchObject({ behavior: 'deny' });
    expect(finishedOf(events, 'sub1')).toMatchObject({ state: AgentState.FAILED, error: SUBAGENT_QUERY_ENDED_REASON });
    expect(sessionDone).toHaveBeenCalled();
  });

  it('fails a sub-agent still running when the session is stopped', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    spawnBackground(runner, fake.queries[0]!);
    await flush();
    await runner.stop();
    expect(finishedOf(events, 'sub1')).toMatchObject({ state: AgentState.FAILED, error: SUBAGENT_SESSION_STOPPED_REASON });
    expect(finishedOf(events, 'main')).toMatchObject({ state: AgentState.STOPPED });
  });
});

describe('the StructuredOutput tool', () => {
  const allow = { hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'allow' } };

  async function structuredQuery(opts: Partial<RunnerOptions> = {}) {
    const r = makeRunner(opts);
    void r.runner.start();
    r.runner.prompt('p1', 'json please', { outputSchema: SCHEMA });
    await flush();
    return { ...r, q: r.fake.queries[1]! };
  }

  it('is allowed for the root agent in a structured query', async () => {
    const { runner, q } = await structuredQuery();
    const out = await q.hook('PreToolUse')(
      { hook_event_name: 'PreToolUse', session_id: SESSION, tool_name: STRUCTURED_OUTPUT_TOOL, tool_use_id: 'so1', tool_input: { answer: 'x' } },
      'so1',
      {},
    );
    expect(out).toEqual(allow);
    await runner.stop();
  });

  it("is denied to a sub-agent: the structured reply is the root agent's only", async () => {
    const { runner, events, q } = await structuredQuery();
    q.feed(init());
    q.feed({ type: 'assistant', parent_tool_use_id: 'call_a', message: { content: [{ type: 'tool_use', id: 'so2', name: STRUCTURED_OUTPUT_TOOL, input: {} }] } });
    await flush();
    const out = await q.hook('PreToolUse')(
      { hook_event_name: 'PreToolUse', session_id: SESSION, agent_id: 'sub1', tool_name: STRUCTURED_OUTPUT_TOOL, tool_use_id: 'so2', tool_input: {} },
      'so2',
      {},
    );
    expect(out).toEqual({
      hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'deny', permissionDecisionReason: SUBAGENT_STRUCTURED_REASON },
    });
    const denied = events.find((e) => e.kind.case === 'toolFinished' && (e.kind.value as ToolFinished).toolCallId === 'so2');
    expect((denied?.kind.value as ToolFinished | undefined)?.error).toBe(SUBAGENT_STRUCTURED_REASON);
    await runner.stop();
  });

  it('is denied in an unstructured query, like any tool outside the allowlist', async () => {
    const { runner, fake } = makeRunner();
    void runner.start();
    const out = await fake.queries[0]!.hook('PreToolUse')(
      { hook_event_name: 'PreToolUse', session_id: SESSION, tool_name: STRUCTURED_OUTPUT_TOOL, tool_use_id: 'so3', tool_input: {} },
      'so3',
      {},
    );
    expect(out).toEqual({
      hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'deny', permissionDecisionReason: DENY_REASON },
    });
    await runner.stop();
  });

  it('is answered by canUseTool too when calls are held for a person, root yes, sub-agent no', async () => {
    const { runner, q } = await structuredQuery({ askPermission: true });
    const canUse = q.options.canUseTool as unknown as (n: string, i: Record<string, unknown>, o: Record<string, unknown>) => Promise<unknown>;
    const signal = new AbortController().signal;
    expect(await canUse(STRUCTURED_OUTPUT_TOOL, { answer: 'x' }, { signal, toolUseID: 'so4' })).toEqual({ behavior: 'allow', updatedInput: { answer: 'x' } });
    expect(await canUse(STRUCTURED_OUTPUT_TOOL, {}, { signal, toolUseID: 'so5', agentID: 'sub1' })).toEqual({
      behavior: 'deny',
      message: SUBAGENT_STRUCTURED_REASON,
    });
    await runner.stop();
  });
});

// IMM-2195: the SDK never sees a pattern (its CLI would run it with
// JavaScript's backtracking RegExp); the harness checks the reply against
// the whole schema afterwards, with RE2.
describe('output schema patterns', () => {
  const PATTERNED = {
    type: 'object',
    properties: { code: { type: 'string', pattern: '^[A-Z]{3}-\\d+$' } },
    required: ['code'],
    additionalProperties: false,
  };

  it('gives the SDK the schema without its patterns and passes a reply that matches them', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'json please', { outputSchema: PATTERNED });
    await flush();
    const q = fake.queries[1]!;
    expect(q.options.outputFormat).toEqual({
      type: 'json_schema',
      schema: { type: 'object', properties: { code: { type: 'string' } }, required: ['code'], additionalProperties: false },
    });
    q.feed(init());
    q.feed(ok({ structured_output: { code: 'ABC-12' } }));
    await flush();
    const [done] = completions(events);
    expect(done!.success).toBe(true);
    expect(done!.failure).toBe(TurnFailure.UNSPECIFIED);
    expect(toJson(ValueSchema, done!.structuredOutput!)).toEqual({ code: 'ABC-12' });
    await runner.stop();
  });

  it('fails a reply that does not match a pattern with STRUCTURED_OUTPUT_INVALID and the reason', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'json please', { outputSchema: PATTERNED });
    await flush();
    const q = fake.queries[1]!;
    q.feed(init());
    q.feed(ok({ structured_output: { code: 'abc-12' } }));
    await flush();
    const [done] = completions(events);
    expect(done!.promptId).toBe('p1');
    expect(done!.success).toBe(false);
    expect(done!.failure).toBe(TurnFailure.STRUCTURED_OUTPUT_INVALID);
    expect(done!.error).toBe(
      `${PATTERN_MISMATCH_REASON} at /code: must match pattern "^[A-Z]{3}-\\d+$". Huddle checks the schema's regular expressions after the reply, so the SDK did not retry`,
    );
    expect(done!.structuredOutput).toBeUndefined();
    await runner.stop();
  });

  it('gives an unpatterned schema to the SDK as it is, with no check after', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'json please', { outputSchema: SCHEMA });
    await flush();
    const q = fake.queries[1]!;
    expect(q.options.outputFormat).toEqual({ type: 'json_schema', schema: SCHEMA });
    q.feed(init());
    // The SDK holds the reply to this schema; the harness does not check it again.
    q.feed(ok({ structured_output: { answer: 7 } }));
    await flush();
    expect(completions(events)[0]!.success).toBe(true);
    await runner.stop();
  });

  it('fails a patterned schema it cannot check without starting a query', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'json please', { outputSchema: { $schema: 'https://example.com/unknown', type: 'object', properties: { a: { pattern: 'x' } } } });
    await flush();
    expect(fake.queries).toHaveLength(1);
    const [done] = completions(events);
    expect(done!.success).toBe(false);
    expect(done!.error).toMatch("The harness cannot check the output schema's patterns");
    await runner.stop();
  });
});

// Unattended sessions (IMM-2217): every query starts with no tools, no MCP,
// no skills, prompts taken as written, and permissions that deny rather than
// ask; the PreToolUse hook denies any call but a structured query's own
// StructuredOutput, and nothing is ever held for a person.
describe('unattended sessions', () => {
  const unattendedOptions = (o: Options) => ({
    tools: o.tools,
    strictMcpConfig: o.strictMcpConfig,
    skills: o.skills,
    verbatimPrompts: o.verbatimPrompts,
    permissionMode: o.permissionMode,
    permissionPrompts: o.permissionPrompts,
    canUseTool: o.canUseTool,
    agents: o.agents,
    mcpServers: o.mcpServers,
    plugins: o.plugins,
    settingSources: o.settingSources,
  });
  const WANT = {
    tools: [],
    strictMcpConfig: true,
    skills: [],
    verbatimPrompts: true,
    permissionMode: 'dontAsk',
    permissionPrompts: 'none',
    canUseTool: undefined,
    agents: undefined,
    mcpServers: undefined,
    plugins: undefined,
    settingSources: [],
  };
  const deny = (reason: string) => ({
    hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'deny', permissionDecisionReason: reason },
  });
  const ALLOW = { hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'allow' } };
  const pre = (q: FakeQuery, id: string, name: string, agentId?: string) =>
    q.hook('PreToolUse')({ hook_event_name: 'PreToolUse', session_id: SESSION, tool_name: name, tool_use_id: id, ...(agentId ? { agent_id: agentId } : {}) }, id, { signal: AbortSignal.abort() });

  it('starts the query with nothing to call and nobody to ask, even with askPermission and allowedTools set', async () => {
    // A "run ls" prompt: the model has no tool to run it with, so it answers
    // in text (the fake plays that answer) and no tool starts.
    const { runner, events, fake } = makeRunner({ unattended: true, askPermission: true, allowedTools: ['Read'] });
    void runner.start();
    runner.prompt('p1', 'run `ls` and report the output');
    await flush();
    expect(fake.queries).toHaveLength(1);
    const q = fake.queries[0]!;
    expect(unattendedOptions(q.options)).toEqual(WANT);
    expect(runner.allowedTools()).toEqual([]);
    q.feed(init());
    q.feed(text('I cannot run commands here.'));
    q.feed(ok());
    await flush();
    const [done] = completions(events);
    expect(done!.promptId).toBe('p1');
    expect(done!.success).toBe(true);
    const kinds = events.map((e) => e.kind.case);
    expect(kinds).not.toContain('toolStarted');
    expect(kinds).not.toContain('permissionRequested');
    expect(kinds).not.toContain('questionAsked');
    await runner.stop();
  });

  it('denies every tool a call reaches the hook with, the default list included, even with askPermission set', async () => {
    const { runner, events, fake } = makeRunner({ unattended: true, askPermission: true });
    void runner.start();
    await flush();
    const q = fake.queries[0]!;
    for (const name of ['Bash', 'Read', 'Agent', 'Skill', 'mcp__x__y', 'AskUserQuestion', STRUCTURED_OUTPUT_TOOL]) {
      expect(await pre(q, `t-${name}`, name), name).toEqual(deny(UNATTENDED_DENY_REASON));
    }
    expect(events.map((e) => e.kind.case)).not.toContain('permissionRequested');
    await runner.stop();
  });

  it('keeps structured output working: the structured query is unattended too, and its StructuredOutput is allowed for the root agent only', async () => {
    const { runner, events, fake } = makeRunner({ unattended: true });
    void runner.start();
    runner.prompt('p1', 'give me json', { outputSchema: SCHEMA });
    await flush();
    expect(fake.queries).toHaveLength(2);
    const q = fake.queries[1]!;
    expect(q.options.outputFormat).toEqual({ type: 'json_schema', schema: SCHEMA });
    expect(unattendedOptions(q.options)).toEqual(WANT);
    expect(await pre(q, 's1', STRUCTURED_OUTPUT_TOOL)).toEqual(ALLOW);
    expect(await pre(q, 's2', STRUCTURED_OUTPUT_TOOL, 'sub-1')).toEqual(deny(SUBAGENT_STRUCTURED_REASON));
    expect(await pre(q, 'b1', 'Bash')).toEqual(deny(UNATTENDED_DENY_REASON));
    q.feed(init());
    q.feed(ok({ structured_output: { answer: 'forty-two' } }));
    await flush();
    const [done] = completions(events);
    expect(done!.success).toBe(true);
    expect(toJson(ValueSchema, done!.structuredOutput!)).toEqual({ answer: 'forty-two' });
    await runner.stop();
  });

  it('sends a follow-up into the running unattended query, so its options and hook cover a folded prompt too (IMM-2209)', async () => {
    const { runner, fake } = makeRunner({ unattended: true });
    void runner.start();
    runner.prompt('p1', 'first');
    await flush();
    const q = fake.queries[0]!;
    q.feed(init());
    q.feed(text('working on it'));
    await flush();
    runner.prompt('p2', 'and also this');
    await flush();
    // No new query: the follow-up goes into the running one, whose options
    // stay unattended (verbatimPrompts covers streamed messages, sdk.d.ts),
    // and whose PreToolUse hook still denies every tool after the fold.
    expect(fake.queries).toHaveLength(1);
    expect(q.prompts).toEqual(['first', 'and also this']);
    expect(unattendedOptions(q.options)).toEqual(WANT);
    expect(await pre(q, 'b2', 'Bash')).toEqual(deny(UNATTENDED_DENY_REASON));
    await runner.stop();
  });

  it('leaves an attended session as it was', async () => {
    const { runner, fake } = makeRunner({ askPermission: true });
    void runner.start();
    await flush();
    const o = fake.queries[0]!.options;
    expect(o.tools).toBeUndefined();
    expect(o.strictMcpConfig).toBeUndefined();
    expect(o.skills).toBeUndefined();
    expect(o.verbatimPrompts).toBeUndefined();
    expect(o.permissionPrompts).toBeUndefined();
    expect(o.permissionMode).toBe('default');
    expect(o.canUseTool).toBeDefined();
    expect(await pre(fake.queries[0]!, 'b1', 'Bash')).toEqual({ hookSpecificOutput: { hookEventName: 'PreToolUse', permissionDecision: 'ask' } });
    await runner.stop();
  });
});

// Temperature (IMM-2219): the SDK has no temperature option, so a prompt's
// temperature goes to the CLI as CLAUDE_CODE_EXTRA_BODY, which it merges
// into the body of the turn's main model calls. The env is fixed when a query starts, so a
// prompt with another temperature swaps the query, as another output
// format does.
describe('temperature turns', () => {
  const extraBody = (q: { options: Options }) => q.options.env?.[EXTRA_BODY_ENV];

  it('runs a turn sent with temperature 0 in a query whose model calls carry temperature 0', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    await flush();
    // The session's first query has no temperature: the provider default.
    expect(extraBody(fake.queries[0]!)).toBeUndefined();
    runner.prompt('p1', 'score this', { temperature: 0 });
    await flush();
    expect(fake.queries).toHaveLength(2);
    expect(fake.queries[0]!.closed()).toBe(true);
    const q = fake.queries[1]!;
    expect(extraBody(q)).toBe('{"temperature":0}');
    expect(q.options.resume).toBe(SESSION);
    expect(q.options.outputFormat).toBeUndefined();
    expect(q.prompts).toEqual(['score this']);
    q.feed(init());
    q.feed(ok());
    await flush();
    const [done] = completions(events);
    expect(done!.promptId).toBe('p1');
    expect(done!.success).toBe(true);
    await runner.stop();
  });

  it('holds a prompt with another temperature that arrives during an open turn, and swaps after it', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'plain');
    await flush();
    const q0 = fake.queries[0]!;
    q0.feed(init());
    q0.feed(text('working'));
    await flush();
    // The turn is open. A prompt of the same format would be pushed at once
    // (IMM-2209); one with a temperature must not be folded into it.
    runner.prompt('p2', 'cold', { temperature: 0 });
    await flush();
    expect(fake.queries).toHaveLength(1);
    expect(q0.prompts).toEqual(['plain']);
    q0.feed(ok());
    await flush();
    expect(fake.queries).toHaveLength(2);
    expect(q0.prompts).toEqual(['plain']);
    expect(extraBody(fake.queries[1]!)).toBe('{"temperature":0}');
    expect(fake.queries[1]!.prompts).toEqual(['cold']);
    fake.queries[1]!.feed(ok());
    await flush();
    expect(completions(events).map((c) => [c.promptId, c.success])).toEqual([
      ['p1', true],
      ['p2', true],
    ]);
    await runner.stop();
  });

  it('keeps an extra body the environment already sets, adding the temperature to it', async () => {
    const { runner, fake } = makeRunner({ env: { [EXTRA_BODY_ENV]: '{"metadata":{"user_id":"u"},"temperature":1}' } });
    void runner.start();
    await flush();
    expect(extraBody(fake.queries[0]!)).toBe('{"metadata":{"user_id":"u"},"temperature":1}');
    runner.prompt('p1', 'cold', { temperature: 0.3 });
    await flush();
    expect(extraBody(fake.queries[1]!)).toBe('{"metadata":{"user_id":"u"},"temperature":0.3}');
    await runner.stop();
  });

  it('builds the extra body from an unset, empty, non-object or invalid value', () => {
    expect(extraBodyWithTemperature(undefined, 0)).toBe('{"temperature":0}');
    expect(extraBodyWithTemperature('', 0)).toBe('{"temperature":0}');
    expect(extraBodyWithTemperature('[1]', 0)).toBe('{"temperature":0}');
    expect(extraBodyWithTemperature('null', 0)).toBe('{"temperature":0}');
    expect(extraBodyWithTemperature('{not json', 0)).toBe('{"temperature":0}');
    expect(extraBodyWithTemperature('{"a":1}', 0.5)).toBe('{"a":1,"temperature":0.5}');
  });

  it('reuses a query for the same temperature and swaps for another or none', async () => {
    const { runner, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'plain');
    await flush();
    fake.queries[0]!.feed(init());
    fake.queries[0]!.feed(ok());
    await flush();
    runner.prompt('p2', 'cold', { temperature: 0.2 });
    await flush();
    expect(fake.queries).toHaveLength(2);
    fake.queries[1]!.feed(ok());
    await flush();
    runner.prompt('p3', 'cold again', { temperature: 0.2 });
    await flush();
    expect(fake.queries).toHaveLength(2);
    expect(fake.queries[1]!.prompts).toEqual(['cold', 'cold again']);
    fake.queries[1]!.feed(ok());
    await flush();
    runner.prompt('p4', 'warm', { temperature: 0.9 });
    await flush();
    expect(fake.queries).toHaveLength(3);
    expect(extraBody(fake.queries[2]!)).toBe('{"temperature":0.9}');
    fake.queries[2]!.feed(ok());
    await flush();
    runner.prompt('p5', 'default');
    await flush();
    expect(fake.queries).toHaveLength(4);
    expect(extraBody(fake.queries[3]!)).toBeUndefined();
    expect(fake.queries[3]!.prompts).toEqual(['default']);
    await runner.stop();
  });

  it('runs a structured prompt with a temperature in one query with both', async () => {
    const { runner, events, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'json, cold', { outputSchema: SCHEMA, temperature: 0 });
    await flush();
    expect(fake.queries).toHaveLength(2);
    const q = fake.queries[1]!;
    expect(q.options.outputFormat).toEqual({ type: 'json_schema', schema: SCHEMA });
    expect(extraBody(q)).toBe('{"temperature":0}');
    q.feed(init());
    q.feed(ok({ structured_output: { answer: 'x' } }));
    await flush();
    // Same schema, no temperature: another query.
    runner.prompt('p2', 'json, default', { outputSchema: SCHEMA });
    await flush();
    expect(fake.queries).toHaveLength(3);
    expect(extraBody(fake.queries[2]!)).toBeUndefined();
    expect(fake.queries[2]!.options.outputFormat).toEqual({ type: 'json_schema', schema: SCHEMA });
    expect(completions(events)[0]!.success).toBe(true);
    await runner.stop();
  });

  it('starts the next query with the queued prompt\'s temperature when a structured query fails', async () => {
    const { runner, fake } = makeRunner();
    void runner.start();
    runner.prompt('p1', 'json please', { outputSchema: { type: 'object', properties: { a: { type: 'string', pattern: '(?i)abc' } } }, temperature: 0 });
    await flush();
    runner.prompt('p2', 'plain, warm', { temperature: 0.7 });
    fake.queries[1]!.fail(new Error('Claude Code process exited with code 1'));
    await flush();
    expect(fake.queries).toHaveLength(3);
    expect(extraBody(fake.queries[2]!)).toBe('{"temperature":0.7}');
    expect(fake.queries[2]!.prompts).toEqual(['plain, warm']);
    await runner.stop();
  });

  it('keeps an unattended query unattended with a temperature', async () => {
    const { runner, fake } = makeRunner({ unattended: true });
    void runner.start();
    runner.prompt('p1', 'untrusted, cold', { temperature: 0 });
    await flush();
    const q = fake.queries[1]!;
    expect(extraBody(q)).toBe('{"temperature":0}');
    expect(q.options.tools).toEqual([]);
    expect(q.options.permissionMode).toBe('dontAsk');
    await runner.stop();
  });
});
