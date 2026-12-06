import { describe, expect, it } from 'vitest';
import { create } from '@bufbuild/protobuf';
import {
  DISPATCH_TOOL_DESCRIPTION,
  DISPATCH_CANCELLED_REASON,
  DISPATCH_DETACHED_TEXT,
  DISPATCH_EMPTY_PROMPT_REASON,
  DISPATCH_LOST_REASON,
  DISPATCH_SERVER,
  DISPATCH_TIMEOUT_MS,
  DISPATCH_TOOL,
  DISPATCH_UNREACHABLE_REASON,
  DispatchBroker,
  createDispatchServer,
  runDispatchTool,
} from './dispatch.js';
import { DispatchResultSchema, type DispatchRequested } from './gen/huddle/harness/v1/harness_pb.js';

// What a promise holds once the microtasks have run, or PENDING: a call that
// never settles fails the assertion at once instead of by a test timeout.
async function peek<T>(p: Promise<T>): Promise<T | 'PENDING'> {
  await new Promise((r) => setImmediate(r));
  return Promise.race([p, Promise.resolve('PENDING' as const)]);
}

function rig(cancelWaitMs = 60_000) {
  const sent: DispatchRequested[] = [];
  let n = 0;
  const live = { value: true };
  const cancels: string[] = [];
  const detaches: string[] = [];
  const broker = new DispatchBroker(
    (req) => {
      if (live.value) sent.push(req);
      return live.value;
    },
    () => `req-${++n}`,
    (id) => {
      cancels.push(id);
      return live.value;
    },
    cancelWaitMs,
    (id) => {
      detaches.push(id);
      return live.value;
    },
  );
  return { broker, sent, live, cancels, detaches };
}

const detachAck = (requestId: string) => create(DispatchResultSchema, { requestId, detached: true, text: 'kept' });

const answer = (requestId: string, over: Partial<{ text: string; error: string; branch: string; head: string; childSessionId: string; childTitle: string }> = {}) =>
  create(DispatchResultSchema, { requestId, ...over });

describe('DispatchBroker (IMM-2655)', () => {
  it('sends the request and resolves with the result that has its request id', async () => {
    const { broker, sent } = rig();
    const p = broker.dispatch({ prompt: 'review it', agentType: 'reviewer', image: 'img-2' }, 'toolu_1');
    expect(sent).toHaveLength(1);
    expect(sent[0]).toMatchObject({ requestId: 'req-1', toolCallId: 'toolu_1', prompt: 'review it', agentType: 'reviewer', image: 'img-2' });
    expect(broker.size()).toBe(1);
    expect(broker.resolve(answer('req-1', { text: 'two findings', branch: 'huddle/c1', head: 'abc' }))).toBe(true);
    await expect(p).resolves.toEqual({ ok: true, text: 'two findings', branch: 'huddle/c1', head: 'abc' });
    expect(broker.size()).toBe(0);
  });

  it('sends the provider and model the call names, and empty strings when it names none (IMM-2882)', () => {
    const { broker, sent } = rig();
    void broker.dispatch({ prompt: 'code it', provider: 'local', model: 'qwen3' }, 't1');
    void broker.dispatch({ prompt: 'plain' }, 't2');
    expect(sent[0]).toMatchObject({ provider: 'local', model: 'qwen3' });
    expect(sent[1]).toMatchObject({ provider: '', model: '' });
  });

  it('the tool passes model and provider from its input to the request (IMM-2882)', () => {
    const { broker, sent } = rig();
    void runDispatchTool(broker, { prompt: 'go', provider: 'local', model: 'qwen3' }, undefined);
    expect(sent[0]).toMatchObject({ prompt: 'go', provider: 'local', model: 'qwen3' });
  });

  it('an error result is a failure, even beside text', async () => {
    const { broker } = rig();
    const p = broker.dispatch({ prompt: 'x' }, 't');
    broker.resolve(answer('req-1', { error: 'child ran out of memory', text: 'partial' }));
    await expect(p).resolves.toEqual({ ok: false, error: 'child ran out of memory' });
  });

  it('two concurrent dispatches are matched by request id, in either order', async () => {
    const { broker, sent } = rig();
    const a = broker.dispatch({ prompt: 'a' }, 'toolu_a');
    const b = broker.dispatch({ prompt: 'b' }, 'toolu_b');
    expect(sent.map((r) => r.requestId)).toEqual(['req-1', 'req-2']);
    broker.resolve(answer('req-2', { text: 'B' }));
    expect(await peek(b)).toMatchObject({ ok: true, text: 'B' });
    expect(await peek(a)).toBe('PENDING');
    expect(broker.size()).toBe(1);
    broker.resolve(answer('req-1', { error: 'A failed' }));
    expect(await peek(a)).toEqual({ ok: false, error: 'A failed' });
  });

  it('drops a result for an unknown or already answered request id', async () => {
    const { broker } = rig();
    const p = broker.dispatch({ prompt: 'x' }, 't');
    expect(broker.resolve(answer('nope', { text: 'late' }))).toBe(false);
    expect(broker.resolve(answer('req-1', { text: 'first' }))).toBe(true);
    expect(broker.resolve(answer('req-1', { text: 'second' }))).toBe(false);
    await expect(p).resolves.toMatchObject({ text: 'first' });
  });

  it('failAll ends every pending call and leaves nothing behind (a stop while pending)', async () => {
    const { broker } = rig();
    const a = broker.dispatch({ prompt: 'a' }, 'ta');
    const b = broker.dispatch({ prompt: 'b' }, 'tb');
    broker.failAll();
    expect(await peek(a)).toEqual({ ok: false, error: DISPATCH_LOST_REASON });
    expect(await peek(b)).toEqual({ ok: false, error: DISPATCH_LOST_REASON });
    expect(broker.size()).toBe(0);
    // A result arriving afterwards finds nothing.
    expect(broker.resolve(answer('req-1', { text: 'late' }))).toBe(false);
  });

  it('a call aborted by the CLI settles on the server error reply, alone, and removes its listener (IMM-2659)', async () => {
    const { broker } = rig();
    const ac = new AbortController();
    const a = broker.dispatch({ prompt: 'a' }, 'ta', ac.signal);
    const b = broker.dispatch({ prompt: 'b' }, 'tb');
    ac.abort();
    // Still pending: the parent's slot is yielded until the server answers.
    expect(await peek(a)).toBe('PENDING');
    expect(broker.size()).toBe(2);
    expect(broker.resolve(answer('req-1', { error: 'the dispatch was cancelled, so the sub-agent was stopped [worktree kept at /w]' }))).toBe(true);
    expect(await peek(a)).toEqual({ ok: false, error: 'the dispatch was cancelled, so the sub-agent was stopped [worktree kept at /w]' });
    expect(await peek(b)).toBe('PENDING');
    expect(broker.size()).toBe(1);
    broker.resolve(answer('req-2', { text: 'B' }));
    await expect(b).resolves.toMatchObject({ ok: true });
  });

  it('an aborted call whose reply never comes settles with the cancelled error after the wait (IMM-2659)', async () => {
    const { broker } = rig(20);
    const ac = new AbortController();
    const a = broker.dispatch({ prompt: 'a' }, 'ta', ac.signal);
    ac.abort();
    expect(await peek(a)).toBe('PENDING');
    // Bounded poll: the timer fires once, so the first settled read is the answer.
    let got: unknown = 'PENDING';
    for (let i = 0; i < 100 && got === 'PENDING'; i++) {
      await new Promise((r) => setTimeout(r, 10));
      got = await peek(a);
    }
    expect(got).toEqual({ ok: false, error: DISPATCH_CANCELLED_REASON });
    expect(broker.size()).toBe(0);
  });

  it('a reply after the abort wait ran out is dropped (IMM-2659)', async () => {
    const { broker } = rig(5);
    const ac = new AbortController();
    const a = broker.dispatch({ prompt: 'a' }, 'ta', ac.signal);
    ac.abort();
    await expect(a).resolves.toEqual({ ok: false, error: DISPATCH_CANCELLED_REASON });
    expect(broker.resolve(answer('req-1', { error: 'late' }))).toBe(false);
  });

  it('an interrupt (cancelAll) settles an aborting call at once without a second cancel (IMM-2659)', async () => {
    const { broker, cancels } = rig();
    const ac = new AbortController();
    const a = broker.dispatch({ prompt: 'a' }, 'ta', ac.signal);
    ac.abort();
    broker.cancelAll();
    expect(await peek(a)).toEqual({ ok: false, error: DISPATCH_CANCELLED_REASON });
    expect(cancels).toEqual(['req-1']);
  });

  it('aborting a pending call sends dispatch_cancel for its request id only, once (IMM-2659)', async () => {
    const { broker, cancels } = rig();
    const ac = new AbortController();
    const a = broker.dispatch({ prompt: 'a' }, 'ta', ac.signal);
    const b = broker.dispatch({ prompt: 'b' }, 'tb');
    ac.abort();
    ac.abort();
    expect(cancels).toEqual(['req-1']);
    expect(await peek(a)).toBe('PENDING');
    expect(await peek(b)).toBe('PENDING');
  });

  it('an abort after the result arrived sends no cancel (IMM-2659)', async () => {
    const { broker, cancels } = rig();
    const ac = new AbortController();
    const a = broker.dispatch({ prompt: 'a' }, 'ta', ac.signal);
    broker.resolve(answer('req-1', { text: 'done' }));
    expect(await peek(a)).toMatchObject({ ok: true });
    ac.abort();
    expect(cancels).toEqual([]);
  });

  it('an abort settles the call even when the cancel cannot be sent or throws (IMM-2659)', async () => {
    const throwing = new DispatchBroker(() => true, () => 'r', () => {
      throw new Error('no stream');
    }, 5);
    const ac = new AbortController();
    const a = throwing.dispatch({ prompt: 'a' }, 'ta', ac.signal);
    ac.abort();
    await expect(a).resolves.toEqual({ ok: false, error: DISPATCH_CANCELLED_REASON });
    expect(throwing.size()).toBe(0);
  });

  it('cancelAll withdraws every pending request and ends each call (IMM-2659)', async () => {
    const { broker, cancels } = rig();
    const a = broker.dispatch({ prompt: 'a' }, 'ta');
    const b = broker.dispatch({ prompt: 'b' }, 'tb');
    broker.cancelAll();
    expect(await peek(a)).toEqual({ ok: false, error: DISPATCH_CANCELLED_REASON });
    expect(await peek(b)).toEqual({ ok: false, error: DISPATCH_CANCELLED_REASON });
    expect(cancels.sort()).toEqual(['req-1', 'req-2']);
    expect(broker.size()).toBe(0);
  });

  it('a background call sends background and returns at once with the child id and title (IMM-3096)', async () => {
    const { broker, sent } = rig();
    const p = broker.dispatch({ prompt: 'a', background: true }, 'ta');
    expect(sent[0].background).toBe(true);
    broker.resolve(create(DispatchResultSchema, { requestId: 'req-1', childSessionId: 'child-9', childTitle: 'reviewer' }));
    const o = await p;
    expect(o).toMatchObject({ ok: true, text: expect.stringContaining('(session child-9)') });
    expect(o).toMatchObject({ text: expect.stringContaining('"reviewer"') });
    expect(broker.size()).toBe(0);
  });

  it('an explicit background false sends background false (IMM-3096)', () => {
    const { broker, sent } = rig();
    void broker.dispatch({ prompt: 'a', background: false }, 'ta');
    expect(sent[0].background).toBe(false);
  });

  it('an omitted background is sent unset, so the server decides (IMM-3103)', () => {
    const { broker, sent } = rig();
    void broker.dispatch({ prompt: 'a' }, 'ta');
    broker.canDetach = false;
    void broker.dispatch({ prompt: 'b' }, 'tb');
    void broker.dispatch({ prompt: 'c', background: true }, 'tc');
    expect(sent[0].background).toBeUndefined();
    expect(sent[1].background).toBeUndefined();
    expect(sent[2].background).toBe(true);
  });

  it('an unset call takes either answer: a background start or a blocking result (IMM-3103)', async () => {
    const { broker } = rig();
    const a = broker.dispatch({ prompt: 'a' }, 'ta');
    const b = broker.dispatch({ prompt: 'b' }, 'tb');
    broker.resolve(answer('req-1', { childSessionId: 'c1', childTitle: 'T' }));
    broker.resolve(answer('req-2', { text: 'the reply', childSessionId: 'c2' }));
    expect(await a).toMatchObject({ ok: true, text: expect.stringContaining('in the background') });
    expect(await b).toMatchObject({ ok: true, text: 'the reply' });
  });

  it('an unset call interrupted before its answer detaches once, and the server\'s background answer afterwards is ignored (IMM-3103)', async () => {
    const { broker, cancels, detaches } = rig();
    const ac = new AbortController();
    const a = broker.dispatch({ prompt: 'a' }, 'ta', ac.signal);
    broker.beginInterrupt();
    ac.abort();
    broker.detachAll();
    expect(detaches).toEqual(['req-1']);
    expect(cancels).toEqual([]);
    expect(await a).toMatchObject({ ok: true });
    // The server chose background: it answers at once, then acks the detach.
    // The first answer makes the harness resend the detach (the server only
    // acks it for a background call, its watcher delivering once).
    broker.resolve(answer('req-1', { childSessionId: 'c1', childTitle: 'T' }));
    expect(detaches).toEqual(['req-1', 'req-1']);
    broker.resolve(detachAck('req-1'));
    expect(broker.size()).toBe(0);
  });

  it('runDispatchTool: an omitted background call, then an interrupt, ends ok and detaches (IMM-3103)', async () => {
    const { broker, sent, cancels, detaches } = rig();
    const ac = new AbortController();
    const p = runDispatchTool(broker, { prompt: 'go' }, { signal: ac.signal });
    expect(sent[0].background).toBeUndefined();
    broker.beginInterrupt();
    ac.abort();
    broker.detachAll();
    const r = await p;
    expect(r.isError).toBeUndefined();
    expect(detaches).toEqual(['req-1']);
    expect(cancels).toEqual([]);
    broker.resolve(detachAck('req-1'));
    expect(broker.size()).toBe(0);
  });

  it('a refused background call is still an error result (IMM-3096)', async () => {
    const { broker } = rig();
    const p = broker.dispatch({ prompt: 'a', background: true }, 'ta');
    broker.resolve(answer('req-1', { error: 'dispatch refused: no' }));
    await expect(p).resolves.toEqual({ ok: false, error: 'dispatch refused: no' });
  });

  it('detachAll sends dispatch_detach, never dispatch_cancel, and ends each call ok (IMM-3096)', async () => {
    const { broker, cancels, detaches } = rig();
    const a = broker.dispatch({ prompt: 'a', background: false }, 'ta');
    const b = broker.dispatch({ prompt: 'b', background: false }, 'tb');
    broker.detachAll();
    const ok = { ok: true, text: DISPATCH_DETACHED_TEXT, branch: '', head: '' };
    expect(await peek(a)).toEqual(ok);
    expect(await peek(b)).toEqual(ok);
    expect(detaches.sort()).toEqual(['req-1', 'req-2']);
    expect(cancels).toEqual([]);
    // The entries stay until the server answers the detach (IMM-3096).
    expect(broker.size()).toBe(2);
    expect(broker.resolve(detachAck('req-1'))).toBe(true);
    expect(broker.resolve(detachAck('req-2'))).toBe(true);
    expect(broker.size()).toBe(0);
  });

  it('detachAll leaves a background call pending for the server\'s immediate answer (IMM-3096)', async () => {
    const { broker, cancels, detaches } = rig();
    const bg = broker.dispatch({ prompt: 'a', background: true }, 'ta');
    const fg = broker.dispatch({ prompt: 'b', background: false }, 'tb');
    broker.detachAll();
    expect(detaches).toEqual(['req-2']);
    expect(cancels).toEqual([]);
    expect(await peek(fg)).toMatchObject({ ok: true });
    expect(await peek(bg)).toBe('PENDING');
    expect(broker.size()).toBe(2);
    broker.resolve(answer('req-1', { childSessionId: 'c1', childTitle: 'T' }));
    expect(await bg).toMatchObject({ ok: true, text: expect.stringContaining('c1') });
  });

  it('a result that crosses the detach is not dropped: the detach goes out again and the entry waits for the ack (IMM-3096)', async () => {
    const { broker, detaches } = rig();
    const a = broker.dispatch({ prompt: 'a', background: false }, 'ta');
    broker.detachAll();
    expect(await peek(a)).toMatchObject({ ok: true });
    expect(detaches).toEqual(['req-1']);
    // The child's real result arrives before the ack.
    expect(broker.resolve(answer('req-1', { text: 'the real answer' }))).toBe(true);
    expect(detaches).toEqual(['req-1', 'req-1']);
    expect(broker.size()).toBe(1);
    // Then the server's ack settles the handshake.
    expect(broker.resolve(detachAck('req-1'))).toBe(true);
    expect(broker.size()).toBe(0);
    // Nothing is left to receive a late repeat.
    expect(broker.resolve(detachAck('req-1'))).toBe(false);
  });

  it('resendDetaches repeats every unanswered detach after a hub reconnect, and only those (IMM-3096)', async () => {
    const { broker, live, detaches } = rig();
    const a = broker.dispatch({ prompt: 'a', background: false }, 'ta');
    const b = broker.dispatch({ prompt: 'b', background: false }, 'tb');
    const c = broker.dispatch({ prompt: 'c', background: false }, 'tc');
    // The detach of a and b goes out while the stream is down: it is lost.
    broker.resolve(answer('req-3', { text: 'c done' }));
    expect(await peek(c)).toMatchObject({ ok: true });
    live.value = false;
    broker.detachAll();
    expect(detaches).toEqual(['req-1', 'req-2']);
    expect(await peek(a)).toMatchObject({ ok: true });
    expect(await peek(b)).toMatchObject({ ok: true });
    // The server answers one of them; the stream comes back.
    broker.resolve(detachAck('req-1'));
    live.value = true;
    broker.resendDetaches();
    expect(detaches).toEqual(['req-1', 'req-2', 'req-2']);
    expect(broker.size()).toBe(1);
  });

  it('an interrupt of a session that is itself a sub-agent cancels instead (IMM-3096)', async () => {
    const { broker, cancels, detaches } = rig();
    broker.canDetach = false;
    const a = broker.dispatch({ prompt: 'a', background: false }, 'ta');
    broker.beginInterrupt();
    broker.detachAll();
    expect(await peek(a)).toMatchObject({ ok: false });
    expect(cancels).toEqual(['req-1']);
    expect(detaches).toEqual([]);
    expect(broker.size()).toBe(0);
  });

  it('an abort during an interrupt detaches; an abort outside one still cancels (IMM-3096)', async () => {
    const { broker, cancels, detaches } = rig();
    const ac = new AbortController();
    const a = broker.dispatch({ prompt: 'a', background: false }, 'ta', ac.signal);
    broker.beginInterrupt();
    ac.abort();
    expect(await peek(a)).toMatchObject({ ok: true });
    expect(detaches).toEqual(['req-1']);
    expect(cancels).toEqual([]);
    broker.endInterrupt();
    const ac2 = new AbortController();
    void broker.dispatch({ prompt: 'b', background: false }, 'tb', ac2.signal);
    ac2.abort();
    expect(cancels).toEqual(['req-2']);
  });

  it('failAll (the run ending) sends no cancel: the server stops children with the parent (IMM-2659)', async () => {
    const { broker, cancels } = rig();
    const a = broker.dispatch({ prompt: 'a', background: false }, 'ta');
    broker.failAll();
    expect(await peek(a)).toMatchObject({ ok: false });
    expect(cancels).toEqual([]);
  });

  it('a signal already aborted sends nothing', async () => {
    const { broker, sent, cancels } = rig();
    await expect(broker.dispatch({ prompt: 'a' }, 'ta', AbortSignal.abort())).resolves.toEqual({ ok: false, error: DISPATCH_CANCELLED_REASON });
    expect(sent).toHaveLength(0);
    expect(cancels).toHaveLength(0);
    expect(broker.size()).toBe(0);
  });

  it('fails at once, holding nothing, when the hub stream is not live', async () => {
    const { broker, live } = rig();
    live.value = false;
    expect(await peek(broker.dispatch({ prompt: 'a' }, 'ta'))).toEqual({ ok: false, error: DISPATCH_UNREACHABLE_REASON });
    expect(broker.size()).toBe(0);
  });

  it('fails when the send throws', async () => {
    const broker = new DispatchBroker(() => {
      throw new Error('boom');
    });
    expect(await peek(broker.dispatch({ prompt: 'a' }, 'ta'))).toEqual({ ok: false, error: DISPATCH_UNREACHABLE_REASON });
    expect(broker.size()).toBe(0);
  });

  it('refuses an empty prompt without sending', async () => {
    const { broker, sent } = rig();
    expect(await peek(broker.dispatch({ prompt: '  \n' }, 'ta'))).toEqual({ ok: false, error: DISPATCH_EMPTY_PROMPT_REASON });
    expect(sent).toHaveLength(0);
  });

  it('uses the request id as the tool call id when the CLI gave none, and the description as the label', () => {
    const { broker, sent } = rig();
    void broker.dispatch({ prompt: 'a', description: 'scan the logs' }, '');
    expect(sent[0]).toMatchObject({ toolCallId: 'req-1', agentType: 'scan the logs', image: '' });
  });
});

describe('dispatch_agent tool handler', () => {
  it('reads the tool use id from the call metadata and returns the reply as text', async () => {
    const { broker, sent } = rig();
    const p = runDispatchTool(broker, { prompt: 'go', agent_type: 'explorer' }, { _meta: { 'claudecode/toolUseId': 'toolu_9' }, signal: new AbortController().signal });
    expect(sent[0]).toMatchObject({ toolCallId: 'toolu_9', agentType: 'explorer' });
    broker.resolve(answer('req-1', { text: 'found it', branch: 'huddle/x', head: 'abc123' }));
    const res = await p;
    expect(res.isError).toBeUndefined();
    expect(res.content[0].text).toContain('found it');
    expect(res.content[0].text).toContain('branch huddle/x at abc123');
  });

  it('returns an error tool result, not a throw, for an error result', async () => {
    const { broker } = rig();
    const p = runDispatchTool(broker, { prompt: 'go' }, undefined);
    broker.resolve(answer('req-1', { error: 'dispatch refused: 5 sub-agents are already running' }));
    await expect(p).resolves.toEqual({ content: [{ type: 'text', text: 'dispatch refused: 5 sub-agents are already running' }], isError: true });
  });

  it('a stop while pending returns an error result and does not hang', async () => {
    const { broker } = rig();
    const p = runDispatchTool(broker, { prompt: 'go' }, {});
    broker.failAll();
    expect(await peek(p)).toMatchObject({ isError: true });
  });

  it('the CLI aborting the call ends it', async () => {
    const { broker } = rig();
    const ac = new AbortController();
    const p = runDispatchTool(broker, { prompt: 'go' }, { signal: ac.signal });
    ac.abort();
    broker.resolve(answer('req-1', { error: 'cancelled' }));
    expect(await peek(p)).toMatchObject({ isError: true });
    expect(broker.size()).toBe(0);
  });
});

describe('createDispatchServer', () => {
  it('is an SDK server named huddle with a timeout long enough for a long child', () => {
    const server = createDispatchServer(rig().broker);
    expect(server.type).toBe('sdk');
    expect(server.name).toBe(DISPATCH_SERVER);
    expect(server.timeout).toBe(DISPATCH_TIMEOUT_MS);
    expect(server.timeout).toBeGreaterThanOrEqual(60 * 60 * 1000);
    expect(server.instance).toBeDefined();
    expect(DISPATCH_TOOL).toBe('mcp__huddle__dispatch_agent');
  });
});

describe('dispatch_agent description (IMM-3099)', () => {
  it('tells the parent a child pushes its branch because /repos is private to its pod', () => {
    expect(DISPATCH_TOOL_DESCRIPTION).toContain('/repos');
    expect(DISPATCH_TOOL_DESCRIPTION).toContain('push its branch to origin');
    expect(DISPATCH_TOOL_DESCRIPTION).toContain('git fetch');
  });

  it('the description makes background the default and says to end the turn (IMM-3103)', () => {
    expect(DISPATCH_TOOL_DESCRIPTION).toContain('By default the call returns at once');
    expect(DISPATCH_TOOL_DESCRIPTION).toContain('end your turn');
    expect(DISPATCH_TOOL_DESCRIPTION).toContain('[Sub-agent finished]');
    expect(DISPATCH_TOOL_DESCRIPTION).toContain('background: false');
    expect(DISPATCH_TOOL_DESCRIPTION).toContain('wait is short');
    expect(DISPATCH_TOOL_DESCRIPTION).toContain('waits by default');
  });
});
